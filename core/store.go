package core

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db      *sql.DB
	vault   *Vault
	dataDir string
}

func OpenStore(dataDir string, vault *Vault) (*Store, error) {
	// A staged restore (see backup.go) is applied before the
	// database is opened, so the swap never fights a live handle.
	if err := applyPendingRestore(dataDir); err != nil {
		return nil, fmt.Errorf("apply pending restore: %w", err)
	}
	dsn := "file:" + filepath.Join(dataDir, "youshu.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // sqlite: serialize writers
	s := &Store{db: db, vault: vault, dataDir: dataDir}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS accounts(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			email TEXT NOT NULL UNIQUE,
			provider TEXT NOT NULL,
			imap_host TEXT NOT NULL,
			imap_port INTEGER NOT NULL DEFAULT 993,
			auth_code_enc TEXT NOT NULL,
			history_range TEXT NOT NULL DEFAULT '90d',
			last_uid INTEGER NOT NULL DEFAULT 0,
			uid_validity INTEGER NOT NULL DEFAULT 0,
			last_sync_at INTEGER,
			last_error TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS messages(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			folder TEXT NOT NULL DEFAULT 'INBOX',
			uid INTEGER NOT NULL,
			message_id TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL DEFAULT '',
			from_addr TEXT NOT NULL DEFAULT '',
			to_addr TEXT NOT NULL DEFAULT '',
			date INTEGER NOT NULL DEFAULT 0,
			snippet TEXT NOT NULL DEFAULT '',
			body_text TEXT NOT NULL DEFAULT '',
			body_html TEXT NOT NULL DEFAULT '',
			seen INTEGER NOT NULL DEFAULT 0,
			flagged INTEGER NOT NULL DEFAULT 0,
			has_attach INTEGER NOT NULL DEFAULT 0,
			size INTEGER NOT NULL DEFAULT 0,
			UNIQUE(account_id, folder, uid))`,
		`CREATE INDEX IF NOT EXISTS idx_msg_date ON messages(date DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_msg_unseen ON messages(seen, date DESC)`,
		`CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS mcp_tokens(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			scope TEXT NOT NULL, -- read | organize | send
			created_at INTEGER NOT NULL)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	// FTS5 full-text index; fall back to LIKE if unavailable.
	if _, err := s.db.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(subject, from_addr, body_text, content='messages', content_rowid='id')`); err == nil {
		s.db.Exec(`CREATE TRIGGER IF NOT EXISTS msg_ai AFTER INSERT ON messages BEGIN
			INSERT INTO messages_fts(rowid, subject, from_addr, body_text) VALUES (new.id, new.subject, new.from_addr, new.body_text); END`)
		s.db.Exec(`CREATE TRIGGER IF NOT EXISTS msg_ad AFTER DELETE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, subject, from_addr, body_text) VALUES('delete', old.id, old.subject, old.from_addr, old.body_text); END`)
	}
	// v6 columns first: earlier migrations' backfills read accounts
	// through ListAccounts, which selects the newest columns.
	if err := s.migrateV6Columns(); err != nil {
		return err
	}
	if err := s.migrateV2(); err != nil {
		return err
	}
	if err := s.migrateV3(); err != nil {
		return err
	}
	if err := s.migrateV4(); err != nil {
		return err
	}
	if err := s.migrateV5(); err != nil {
		return err
	}
	if err := s.migrateV6(); err != nil {
		return err
	}
	if err := s.migrateV7(); err != nil {
		return err
	}
	if err := s.migrateV8(); err != nil {
		return err
	}
	return s.migrateV9()
}

// migrateV9 (v0.9.1): adjustable history range after account setup.
// accounts.history_backfill marks a widened range (cursor-0 syncs
// skip already-stored UIDs); pop3_uidls.downloaded distinguishes
// UIDLs actually downloaded (never re-fetch, even after local
// deletion) from ones only history-filtered/baselined (forgotten
// when the range widens so older mail can backfill). Columns are
// added early in migrateV6Columns; here we backfill downloaded from
// existing messages and stamp the schema version. Purely additive.
func (s *Store) migrateV9() error {
	if s.schemaVersionAtLeast(9) {
		return nil
	}
	if _, err := s.db.Exec(`UPDATE pop3_uidls SET downloaded=1
		WHERE EXISTS (SELECT 1 FROM messages
			WHERE messages.account_id=pop3_uidls.account_id
			AND messages.pop3_uidl=pop3_uidls.uidl)`); err != nil {
		return fmt.Errorf("migrate v9: %w", err)
	}
	return s.SetSetting("schema_version", "9")
}

// schemaVersionAtLeast compares the stored schema_version numerically
// (string comparison breaks at "10").
func (s *Store) schemaVersionAtLeast(n int) bool {
	v, ok := s.GetSetting("schema_version")
	if !ok {
		return false
	}
	cur, err := strconv.Atoi(v)
	return err == nil && cur >= n
}

// migrateV8 (v0.8.0): saved searches for the advanced search syntax.
// Backup/restore and account export need no schema change (they work
// on the database file / existing tables). Purely additive.
func (s *Store) migrateV8() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS saved_searches(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		query TEXT NOT NULL,
		sort_order INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("migrate v8: %w", err)
	}
	if s.schemaVersionAtLeast(8) {
		return nil
	}
	return s.SetSetting("schema_version", "8")
}

// migrateV6 (v0.6.0): real-time + protocol completion — per-account
// IMAP IDLE switch, POP3 server settings + deletion policy, POP3 UIDL
// dedup table (remembered even after local deletion so mail is never
// re-downloaded), message POP3 UIDL, and last-new-mail timestamp.
// Purely additive: existing accounts/messages/tokens/drafts untouched;
// existing IMAP accounts get IDLE on and POP3 presets backfilled.
func (s *Store) migrateV6() error {
	if err := s.migrateV6Columns(); err != nil {
		return err
	}
	if v, ok := s.GetSetting("schema_version"); ok && v >= "6" {
		return nil
	}
	// Backfill POP3 presets so switching an existing account to POP3
	// in the edit form starts from the right server.
	accounts, err := s.ListAccounts()
	if err != nil {
		return err
	}
	for _, a := range accounts {
		if a.POP3Host == "" {
			host, port := POP3Preset(a.Provider, a.Email)
			if _, err := s.db.Exec(`UPDATE accounts SET pop3_host=?, pop3_port=? WHERE id=?`, host, port, a.ID); err != nil {
				return err
			}
		}
	}
	return s.SetSetting("schema_version", "6")
}

// migrateV6Columns adds the v6 columns/tables (idempotent).
func (s *Store) migrateV6Columns() error {
	addCol := func(table, col, decl string) error {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, table, col).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col + ` ` + decl); err != nil {
				return fmt.Errorf("migrate v6: %w", err)
			}
		}
		return nil
	}
	cols := []struct{ table, col, decl string }{
		{"accounts", "idle_enabled", `INTEGER NOT NULL DEFAULT 1`},
		{"accounts", "pop3_host", `TEXT NOT NULL DEFAULT ''`},
		{"accounts", "pop3_port", `INTEGER NOT NULL DEFAULT 995`},
		{"accounts", "pop3_security", `TEXT NOT NULL DEFAULT 'ssl'`},
		{"accounts", "pop3_delete_policy", `TEXT NOT NULL DEFAULT 'never'`},
		{"accounts", "last_new_mail_at", `INTEGER`},
		{"accounts", "history_backfill", `INTEGER NOT NULL DEFAULT 0`},
		{"messages", "pop3_uidl", `TEXT NOT NULL DEFAULT ''`},
	}
	for _, c := range cols {
		if err := addCol(c.table, c.col, c.decl); err != nil {
			return err
		}
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS pop3_uidls(
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			uidl TEXT NOT NULL,
			first_seen_at INTEGER NOT NULL,
			PRIMARY KEY(account_id, uidl))`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_msg_pop3_uidl
			ON messages(account_id, pop3_uidl) WHERE pop3_uidl<>''`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate v6: %w", err)
		}
	}
	// v9 column on the table just ensured above.
	if err := addCol("pop3_uidls", "downloaded", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	return nil
}

// migrateV5 (v0.5.0): organize system — per-account folders with
// per-folder sync cursors, attachment metadata (bytes fetched on
// demand), and a local \Deleted marker. Purely additive; the INBOX
// folder row is seeded from the account cursor so existing mail and
// sync state carry over untouched.
func (s *Store) migrateV5() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS folders(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			display_name TEXT NOT NULL DEFAULT '',
			delimiter TEXT NOT NULL DEFAULT '',
			flags TEXT NOT NULL DEFAULT '',
			special_use TEXT NOT NULL DEFAULT '',
			selectable INTEGER NOT NULL DEFAULT 1,
			last_uid INTEGER NOT NULL DEFAULT 0,
			uid_validity INTEGER NOT NULL DEFAULT 0,
			last_sync_at INTEGER,
			UNIQUE(account_id, name))`,
		`CREATE TABLE IF NOT EXISTS attachments(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			part_id TEXT NOT NULL,
			filename TEXT NOT NULL DEFAULT '',
			content_type TEXT NOT NULL DEFAULT '',
			size INTEGER NOT NULL DEFAULT 0,
			encoding TEXT NOT NULL DEFAULT '',
			inline INTEGER NOT NULL DEFAULT 0,
			UNIQUE(message_id, part_id))`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate v5: %w", err)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('messages') WHERE name='deleted'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := s.db.Exec(`ALTER TABLE messages ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("migrate v5: %w", err)
		}
	}
	if v, ok := s.GetSetting("schema_version"); ok && v >= "5" {
		return nil
	}
	// Seed INBOX folder rows from account cursors.
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO folders(account_id,name,display_name,special_use,last_uid,uid_validity,last_sync_at)
		SELECT id,'INBOX','INBOX','inbox',last_uid,uid_validity,last_sync_at FROM accounts`); err != nil {
		return fmt.Errorf("migrate v5 seed: %w", err)
	}
	return s.SetSetting("schema_version", "5")
}

// migrateV4 (v0.4.0): sending — local drafts (shared by UI and MCP for
// the AI-draft approval flow) and sent records doubling as the send
// audit trail. Purely additive; existing data untouched.
func (s *Store) migrateV4() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS drafts(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			source TEXT NOT NULL DEFAULT 'ui',
			to_addr TEXT NOT NULL DEFAULT '',
			cc_addr TEXT NOT NULL DEFAULT '',
			bcc_addr TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL DEFAULT '',
			body TEXT NOT NULL DEFAULT '',
			in_reply_to TEXT NOT NULL DEFAULT '',
			references_hdr TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS draft_attachments(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			draft_id INTEGER NOT NULL REFERENCES drafts(id) ON DELETE CASCADE,
			filename TEXT NOT NULL,
			content_type TEXT NOT NULL DEFAULT '',
			data BLOB NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS sent_mails(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			source TEXT NOT NULL DEFAULT 'ui',
			to_addr TEXT NOT NULL DEFAULT '',
			cc_addr TEXT NOT NULL DEFAULT '',
			bcc_addr TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL DEFAULT '',
			body TEXT NOT NULL DEFAULT '',
			message_id TEXT NOT NULL DEFAULT '',
			append_status TEXT NOT NULL DEFAULT '',
			sent_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS sent_attachments(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			sent_id INTEGER NOT NULL REFERENCES sent_mails(id) ON DELETE CASCADE,
			filename TEXT NOT NULL,
			content_type TEXT NOT NULL DEFAULT '',
			size INTEGER NOT NULL DEFAULT 0)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate v4: %w", err)
		}
	}
	if v, ok := s.GetSetting("schema_version"); ok && v >= "4" {
		return nil
	}
	return s.SetSetting("schema_version", "4")
}

// migrateV2 (v0.2.0): sender name/address columns, snippet regeneration,
// and a one-time resync reset so dates/snippets stored by v0.1 (which fell
// back to sync time and leaked CSS/JS into snippets) get repaired from the
// server. Existing rows are kept; UpsertMessage refreshes their metadata.
func (s *Store) migrateV2() error {
	for _, col := range []string{"from_name", "from_email"} {
		var n int
		err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('messages') WHERE name=?`, col).Scan(&n)
		if err != nil {
			return err
		}
		if n == 0 {
			if _, err := s.db.Exec(`ALTER TABLE messages ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("migrate v2: %w", err)
			}
		}
	}
	if v, ok := s.GetSetting("schema_version"); ok && v >= "2" {
		return nil
	}
	// Backfill sender split + clean snippets from stored bodies.
	rows, err := s.db.Query(`SELECT id, from_addr, body_text, body_html FROM messages`)
	if err != nil {
		return err
	}
	type fix struct {
		id                   int64
		name, email, snippet string
	}
	var fixes []fix
	for rows.Next() {
		var id int64
		var from, bodyText, bodyHTML string
		if err := rows.Scan(&id, &from, &bodyText, &bodyHTML); err != nil {
			rows.Close()
			return err
		}
		name, email := parseFrom(from)
		fixes = append(fixes, fix{id, name, email, MakeSnippet(bodyText, bodyHTML)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, f := range fixes {
		if _, err := s.db.Exec(`UPDATE messages SET from_name=?, from_email=?, snippet=? WHERE id=?`,
			f.name, f.email, f.snippet, f.id); err != nil {
			return err
		}
	}
	if len(fixes) > 0 {
		// Force one full metadata-repair resync per account (dates).
		if _, err := s.db.Exec(`UPDATE accounts SET last_uid=0`); err != nil {
			return err
		}
	}
	return s.SetSetting("schema_version", "2")
}

// migrateV3 (v0.3.0): richer account settings (display name, protocol,
// SMTP preset fields, per-account sync interval, signature/default BCC)
// and MCP token permissions + last-used tracking. Purely additive:
// existing accounts, messages and tokens keep working; old tokens get
// their permissions derived from the legacy scope column.
func (s *Store) migrateV3() error {
	addCol := func(table, col, decl string) error {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, table, col).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col + ` ` + decl); err != nil {
				return fmt.Errorf("migrate v3: %w", err)
			}
		}
		return nil
	}
	cols := []struct{ table, col, decl string }{
		{"accounts", "display_name", `TEXT NOT NULL DEFAULT ''`},
		{"accounts", "protocol", `TEXT NOT NULL DEFAULT 'imap'`},
		{"accounts", "imap_security", `TEXT NOT NULL DEFAULT 'ssl'`},
		{"accounts", "smtp_host", `TEXT NOT NULL DEFAULT ''`},
		{"accounts", "smtp_port", `INTEGER NOT NULL DEFAULT 465`},
		{"accounts", "smtp_security", `TEXT NOT NULL DEFAULT 'ssl'`},
		{"accounts", "sync_interval_min", `INTEGER NOT NULL DEFAULT 5`},
		{"accounts", "signature", `TEXT NOT NULL DEFAULT ''`},
		{"accounts", "default_bcc", `TEXT NOT NULL DEFAULT ''`},
		{"mcp_tokens", "permissions", `TEXT NOT NULL DEFAULT ''`},
		{"mcp_tokens", "last_used_at", `INTEGER`},
	}
	for _, c := range cols {
		if err := addCol(c.table, c.col, c.decl); err != nil {
			return err
		}
	}
	if v, ok := s.GetSetting("schema_version"); ok && v >= "3" {
		return nil
	}
	// Backfill SMTP presets for existing accounts (sending comes later,
	// but the settings UI shows/edits them from v0.3).
	accounts, err := s.ListAccounts()
	if err != nil {
		return err
	}
	for _, a := range accounts {
		if a.SMTPHost == "" {
			host, port := SMTPPreset(a.Provider, a.Email)
			if _, err := s.db.Exec(`UPDATE accounts SET smtp_host=?, smtp_port=? WHERE id=?`, host, port, a.ID); err != nil {
				return err
			}
		}
	}
	return s.SetSetting("schema_version", "3")
}

// DataDir returns the directory holding the database (for diagnostics).
func (s *Store) DataDir() string { return s.dataDir }

// DBSize returns the on-disk database size in bytes (main file + WAL).
func (s *Store) DBSize() int64 {
	var total int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if fi, err := os.Stat(filepath.Join(s.dataDir, "youshu.db"+suffix)); err == nil {
			total += fi.Size()
		}
	}
	return total
}

func (s *Store) Close() error { return s.db.Close() }

// --- settings ---

func (s *Store) GetSetting(key string) (string, bool) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	return v, err == nil
}

// GetSettingDefault returns the setting or def when unset.
func (s *Store) GetSettingDefault(key, def string) string {
	if v, ok := s.GetSetting(key); ok && v != "" {
		return v
	}
	return def
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// --- accounts ---

// normalizeInput fills defaults/presets on an AccountInput in place.
func normalizeInput(in *AccountInput) {
	in.Email = strings.TrimSpace(strings.ToLower(in.Email))
	if in.Provider == "" {
		in.Provider = GuessProvider(in.Email)
	}
	in.Protocol = strings.ToLower(strings.TrimSpace(in.Protocol))
	if in.Protocol != ProtocolPOP3 {
		in.Protocol = ProtocolIMAP
	}
	if in.IMAPHost == "" {
		in.IMAPHost, in.IMAPPort = ProviderPreset(in.Provider, in.Email)
	}
	if in.IMAPPort == 0 {
		in.IMAPPort = 993
	}
	if in.IMAPSecurity == "" {
		in.IMAPSecurity = "ssl"
	}
	if in.POP3Host == "" {
		in.POP3Host, in.POP3Port = POP3Preset(in.Provider, in.Email)
	}
	if in.POP3Port == 0 {
		in.POP3Port = 995
	}
	if in.POP3Security == "" {
		in.POP3Security = "ssl"
	}
	if in.POP3DeletePolicy != POP3DeleteAfterDownload {
		in.POP3DeletePolicy = POP3DeleteNever
	}
	if in.SMTPHost == "" {
		in.SMTPHost, in.SMTPPort = SMTPPreset(in.Provider, in.Email)
	}
	if in.SMTPPort == 0 {
		in.SMTPPort = 465
	}
	if in.SMTPSecurity == "" {
		in.SMTPSecurity = "ssl"
	}
	if in.SyncIntervalMin <= 0 {
		in.SyncIntervalMin = 5
	}
	if !in.HistoryRange.Valid() {
		in.HistoryRange = History90d
	}
}

func (s *Store) CreateAccount(email, provider, host string, port int, authCode string, hr HistoryRange) (*Account, error) {
	return s.CreateAccountFull(AccountInput{
		Email: email, Provider: provider, IMAPHost: host, IMAPPort: port,
		AuthCode: authCode, HistoryRange: hr,
	})
}

// CreateAccountFull inserts an account with all v0.3 settings fields.
func (s *Store) CreateAccountFull(in AccountInput) (*Account, error) {
	normalizeInput(&in)
	enc, err := s.vault.Encrypt(in.AuthCode)
	if err != nil {
		return nil, err
	}
	idle := 1
	if in.IdleEnabled != nil && !*in.IdleEnabled {
		idle = 0
	}
	res, err := s.db.Exec(`INSERT INTO accounts(email,display_name,provider,protocol,imap_host,imap_port,imap_security,
		idle_enabled,pop3_host,pop3_port,pop3_security,pop3_delete_policy,
		smtp_host,smtp_port,smtp_security,sync_interval_min,signature,default_bcc,auth_code_enc,history_range,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Email, in.DisplayName, in.Provider, in.Protocol, in.IMAPHost, in.IMAPPort, in.IMAPSecurity,
		idle, in.POP3Host, in.POP3Port, in.POP3Security, in.POP3DeletePolicy,
		in.SMTPHost, in.SMTPPort, in.SMTPSecurity, in.SyncIntervalMin, in.Signature, in.DefaultBCC,
		enc, string(in.HistoryRange), time.Now().Unix())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetAccount(id)
}

// UpdateAccount edits an account. Empty AuthCode keeps the stored one.
// Changing the mailbox identity (email/host) resets the sync cursor.
//
// History range is adjustable here: widening it arms a backfill —
// IMAP cursors reset to 0 so the next sync searches the wider window
// (already-stored UIDs are skipped, see HistoryBackfill), and POP3
// forgets UIDLs that were only history-filtered/baselined (never
// ones actually downloaded). Narrowing deletes nothing local; it
// only stops future backfill.
func (s *Store) UpdateAccount(id int64, in AccountInput) (*Account, error) {
	old, err := s.GetAccount(id)
	if err != nil {
		return nil, err
	}
	normalizeInput(&in)
	enc := ""
	if in.AuthCode != "" {
		if enc, err = s.vault.Encrypt(in.AuthCode); err != nil {
			return nil, err
		}
	}
	idle := old.IdleEnabled
	if in.IdleEnabled != nil {
		idle = *in.IdleEnabled
	}
	identityChanged := in.Email != old.Email || in.IMAPHost != old.IMAPHost || in.Protocol != old.Protocol
	widened := in.HistoryRange.WiderThan(old.HistoryRange)
	_, err = s.db.Exec(`UPDATE accounts SET email=?,display_name=?,provider=?,protocol=?,
		imap_host=?,imap_port=?,imap_security=?,idle_enabled=?,
		pop3_host=?,pop3_port=?,pop3_security=?,pop3_delete_policy=?,
		smtp_host=?,smtp_port=?,smtp_security=?,
		sync_interval_min=?,signature=?,default_bcc=?,history_range=?,
		auth_code_enc=CASE WHEN ?<>'' THEN ? ELSE auth_code_enc END,
		last_uid=CASE WHEN email<>? OR imap_host<>? OR protocol<>? THEN 0 ELSE last_uid END
		WHERE id=?`,
		in.Email, in.DisplayName, in.Provider, in.Protocol,
		in.IMAPHost, in.IMAPPort, in.IMAPSecurity, b2i(idle),
		in.POP3Host, in.POP3Port, in.POP3Security, in.POP3DeletePolicy,
		in.SMTPHost, in.SMTPPort, in.SMTPSecurity,
		in.SyncIntervalMin, in.Signature, in.DefaultBCC, string(in.HistoryRange),
		enc, enc, in.Email, in.IMAPHost, in.Protocol, id)
	if err != nil {
		return nil, err
	}
	if identityChanged {
		// Stored UIDs belong to the old mailbox; a backfill skip
		// would wrongly suppress the new mailbox's mail.
		s.db.Exec(`UPDATE accounts SET history_backfill=0 WHERE id=?`, id)
		s.db.Exec(`UPDATE folders SET last_uid=0 WHERE account_id=?`, id)
	} else if widened {
		// Arm backfill: reset IMAP cursors so the next sync searches
		// the wider window (stored UIDs skipped, missing fetched);
		// POP3 forgets filtered/baselined UIDLs so older mail is
		// reconsidered under the new range. Downloaded UIDLs stay.
		s.db.Exec(`UPDATE accounts SET last_uid=0, history_backfill=1 WHERE id=?`, id)
		s.db.Exec(`UPDATE folders SET last_uid=0 WHERE account_id=?`, id)
		s.db.Exec(`DELETE FROM pop3_uidls WHERE account_id=? AND downloaded=0`, id)
	}
	return s.GetAccount(id)
}

// UpdateAccountSignature saves the per-account signature / default BCC
// from the account-card quick form.
func (s *Store) UpdateAccountSignature(id int64, signature, defaultBCC string) error {
	_, err := s.db.Exec(`UPDATE accounts SET signature=?, default_bcc=? WHERE id=?`, signature, defaultBCC, id)
	return err
}

func scanAccount(row interface{ Scan(...any) error }) (*Account, error) {
	var a Account
	var hr string
	var idle, backfill int
	var lastSync, lastNewMail sql.NullInt64
	var created int64
	err := row.Scan(&a.ID, &a.Email, &a.DisplayName, &a.Provider, &a.Protocol,
		&a.IMAPHost, &a.IMAPPort, &a.IMAPSecurity, &idle,
		&a.POP3Host, &a.POP3Port, &a.POP3Security, &a.POP3DeletePolicy,
		&a.SMTPHost, &a.SMTPPort, &a.SMTPSecurity,
		&a.SyncIntervalMin, &a.Signature, &a.DefaultBCC,
		&hr, &a.LastUID, &lastSync, &lastNewMail, &a.LastError, &created, &backfill)
	if err != nil {
		return nil, err
	}
	a.IdleEnabled = idle == 1
	a.HistoryBackfill = backfill == 1
	a.HistoryRange = HistoryRange(hr)
	a.CreatedAt = time.Unix(created, 0)
	if lastSync.Valid {
		t := time.Unix(lastSync.Int64, 0)
		a.LastSyncAt = &t
	}
	if lastNewMail.Valid {
		t := time.Unix(lastNewMail.Int64, 0)
		a.LastNewMailAt = &t
	}
	return &a, nil
}

const accountCols = `id,email,display_name,provider,protocol,imap_host,imap_port,imap_security,idle_enabled,pop3_host,pop3_port,pop3_security,pop3_delete_policy,smtp_host,smtp_port,smtp_security,sync_interval_min,signature,default_bcc,history_range,last_uid,last_sync_at,last_new_mail_at,last_error,created_at,history_backfill`

func (s *Store) GetAccount(id int64) (*Account, error) {
	return scanAccount(s.db.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE id=?`, id))
}

func (s *Store) ListAccounts() ([]*Account, error) {
	rows, err := s.db.Query(`SELECT ` + accountCols + ` FROM accounts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAccount(id int64) error {
	_, err := s.db.Exec(`DELETE FROM accounts WHERE id=?`, id)
	return err
}

func (s *Store) AccountAuthCode(id int64) (string, error) {
	var enc string
	if err := s.db.QueryRow(`SELECT auth_code_enc FROM accounts WHERE id=?`, id).Scan(&enc); err != nil {
		return "", err
	}
	return s.vault.Decrypt(enc)
}

func (s *Store) AccountSyncState(id int64) (lastUID, uidValidity uint32, err error) {
	err = s.db.QueryRow(`SELECT last_uid, uid_validity FROM accounts WHERE id=?`, id).Scan(&lastUID, &uidValidity)
	return
}

func (s *Store) UpdateSyncState(id int64, lastUID, uidValidity uint32, syncErr string) error {
	_, err := s.db.Exec(`UPDATE accounts SET last_uid=?, uid_validity=?, last_sync_at=?, last_error=? WHERE id=?`,
		lastUID, uidValidity, time.Now().Unix(), syncErr, id)
	return err
}

// --- messages ---

func (s *Store) UpsertMessage(m *Message) error {
	if m.FromName == "" && m.From != "" {
		m.FromName, m.FromEmail = parseFrom(m.From)
	}
	_, err := s.db.Exec(`INSERT INTO messages(account_id,folder,uid,message_id,subject,from_addr,from_name,from_email,to_addr,date,snippet,body_text,body_html,seen,flagged,deleted,has_attach,size,pop3_uidl)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(account_id,folder,uid) DO UPDATE SET
			message_id=excluded.message_id, subject=excluded.subject,
			from_addr=excluded.from_addr, from_name=excluded.from_name,
			from_email=excluded.from_email, to_addr=excluded.to_addr,
			date=CASE WHEN excluded.date>0 THEN excluded.date ELSE messages.date END,
			snippet=excluded.snippet, body_text=excluded.body_text,
			body_html=excluded.body_html, seen=excluded.seen,
			flagged=excluded.flagged, deleted=excluded.deleted,
			has_attach=excluded.has_attach, size=excluded.size,
			pop3_uidl=CASE WHEN excluded.pop3_uidl<>'' THEN excluded.pop3_uidl ELSE messages.pop3_uidl END`,
		m.AccountID, m.Folder, m.UID, m.MessageID, m.Subject, m.From, m.FromName, m.FromEmail, m.To, m.Date.Unix(),
		m.Snippet, m.BodyText, m.BodyHTML, b2i(m.Seen), b2i(m.Flagged), b2i(m.Deleted), b2i(m.HasAttach), m.Size, m.POP3UIDL)
	if err != nil {
		return err
	}
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM messages WHERE account_id=? AND folder=? AND uid=?`,
		m.AccountID, m.Folder, m.UID).Scan(&id); err == nil {
		m.ID = id
		if m.Attachments != nil {
			return s.ReplaceAttachments(id, m.Attachments)
		}
	}
	return nil
}

// MessageExists reports whether a message row already exists for
// (account, folder, uid) — used to tell genuinely new mail apart from
// metadata-repair re-fetches during sync.
func (s *Store) MessageExists(accountID int64, folder string, uid uint32) bool {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE account_id=? AND folder=? AND uid=?`,
		accountID, folder, uid).Scan(&n)
	return err == nil && n > 0
}

// MessageIDExists reports whether the account already holds a message
// with this Message-ID header (POP3 dedup when switching protocols).
func (s *Store) MessageIDExists(accountID int64, messageID string) bool {
	if messageID == "" {
		return false
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE account_id=? AND message_id=?`,
		accountID, messageID).Scan(&n)
	return err == nil && n > 0
}

// NextLocalUID returns the next locally assigned UID for a folder
// (POP3 mail and local POP3 folder moves have no server UID).
func (s *Store) NextLocalUID(accountID int64, folder string) uint32 {
	var maxUID sql.NullInt64
	s.db.QueryRow(`SELECT MAX(uid) FROM messages WHERE account_id=? AND folder=?`,
		accountID, folder).Scan(&maxUID)
	if maxUID.Valid {
		return uint32(maxUID.Int64) + 1
	}
	return 1
}

// --- POP3 UIDL dedup ---

// POP3SeenUIDLs returns every UIDL already processed for the account
// (downloaded, history-filtered, or baselined), so sync never
// re-downloads — even after the local copy is deleted.
func (s *Store) POP3SeenUIDLs(accountID int64) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT uidl FROM pop3_uidls WHERE account_id=?`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var uidl string
		if err := rows.Scan(&uidl); err != nil {
			return nil, err
		}
		out[uidl] = true
	}
	return out, rows.Err()
}

// RecordPOP3UIDL marks a UIDL as processed without downloading
// (history-filtered or baselined). Widening the history range
// forgets these so the mail is reconsidered.
func (s *Store) RecordPOP3UIDL(accountID int64, uidl string) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO pop3_uidls(account_id,uidl,first_seen_at,downloaded) VALUES(?,?,?,0)`,
		accountID, uidl, time.Now().Unix())
	return err
}

// RecordPOP3UIDLDownloaded marks a UIDL as downloaded (or otherwise
// permanently handled: stored locally, already present by
// Message-ID, unparseable). These are never forgotten, so mail is
// never re-downloaded even after local deletion or range widening.
func (s *Store) RecordPOP3UIDLDownloaded(accountID int64, uidl string) error {
	_, err := s.db.Exec(`INSERT INTO pop3_uidls(account_id,uidl,first_seen_at,downloaded) VALUES(?,?,?,1)
		ON CONFLICT(account_id,uidl) DO UPDATE SET downloaded=1`,
		accountID, uidl, time.Now().Unix())
	return err
}

// TouchLastNewMail records when new INBOX mail last arrived.
func (s *Store) TouchLastNewMail(accountID int64, at time.Time) {
	s.db.Exec(`UPDATE accounts SET last_new_mail_at=? WHERE id=?`, at.Unix(), accountID)
}

// ReplaceAttachments stores attachment metadata for a message,
// replacing any previous rows (sync re-parse).
func (s *Store) ReplaceAttachments(messageID int64, atts []AttachmentMeta) error {
	if _, err := s.db.Exec(`DELETE FROM attachments WHERE message_id=?`, messageID); err != nil {
		return err
	}
	for _, a := range atts {
		if _, err := s.db.Exec(`INSERT OR REPLACE INTO attachments(message_id,part_id,filename,content_type,size,encoding,inline)
			VALUES(?,?,?,?,?,?,?)`, messageID, a.PartID, a.Filename, a.ContentType, a.Size, a.Encoding, b2i(a.Inline)); err != nil {
			return err
		}
	}
	return nil
}

// ListAttachments returns attachment metadata for a message.
func (s *Store) ListAttachments(messageID int64) ([]AttachmentMeta, error) {
	rows, err := s.db.Query(`SELECT id,message_id,part_id,filename,content_type,size,encoding,inline
		FROM attachments WHERE message_id=? ORDER BY id`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttachmentMeta
	for rows.Next() {
		var a AttachmentMeta
		var inline int
		if err := rows.Scan(&a.ID, &a.MessageID, &a.PartID, &a.Filename, &a.ContentType, &a.Size, &a.Encoding, &inline); err != nil {
			return nil, err
		}
		a.Inline = inline == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAttachment returns one attachment row (must belong to messageID).
func (s *Store) GetAttachment(messageID, attachmentID int64) (*AttachmentMeta, error) {
	var a AttachmentMeta
	var inline int
	err := s.db.QueryRow(`SELECT id,message_id,part_id,filename,content_type,size,encoding,inline
		FROM attachments WHERE message_id=? AND id=?`, messageID, attachmentID).
		Scan(&a.ID, &a.MessageID, &a.PartID, &a.Filename, &a.ContentType, &a.Size, &a.Encoding, &inline)
	if err != nil {
		return nil, err
	}
	a.Inline = inline == 1
	return &a, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

type ListOptions struct {
	AccountID        int64  // 0 = all
	Folder           string // raw folder name; "" = any (subject to flags below)
	InboxOnly        bool   // restrict to INBOX (aggregate inbox semantics)
	ExcludeTrashJunk bool   // hide trash/junk folders (starred/attachment views)
	UnseenOnly       bool
	FlaggedOnly      bool
	AttachOnly       bool
	Query            string
	Limit            int
	Offset           int
}

func (s *Store) ListMessages(o ListOptions) ([]*Message, error) {
	if o.Limit <= 0 || o.Limit > 200 {
		o.Limit = 50
	}
	where := []string{"m.deleted=0"}
	var args []any
	if o.AccountID > 0 {
		where = append(where, "m.account_id=?")
		args = append(args, o.AccountID)
	}
	if o.Folder != "" {
		where = append(where, "m.folder=?")
		args = append(args, o.Folder)
	} else if o.InboxOnly {
		where = append(where, "m.folder='INBOX'")
	}
	if o.ExcludeTrashJunk {
		where = append(where, `NOT EXISTS (SELECT 1 FROM folders f
			WHERE f.account_id=m.account_id AND f.name=m.folder
			AND f.special_use IN ('trash','junk'))`)
	}
	if o.UnseenOnly {
		where = append(where, "m.seen=0")
	}
	if o.FlaggedOnly {
		where = append(where, "m.flagged=1")
	}
	if o.AttachOnly {
		where = append(where, "m.has_attach=1")
	}
	join := ""
	if strings.TrimSpace(o.Query) != "" {
		// Advanced search syntax (from:/subject:/is:unread/… plus
		// plain keywords). LIKE-based for substring/CJK friendliness.
		sq, err := ParseSearchQuery(o.Query)
		if err != nil {
			return nil, err
		}
		conds, sargs := sq.searchWhere()
		where = append(where, conds...)
		args = append(args, sargs...)
	}
	q := `SELECT m.id,m.account_id,a.email,m.folder,m.uid,m.message_id,m.subject,m.from_addr,m.from_name,m.from_email,m.to_addr,m.date,m.snippet,m.seen,m.flagged,m.has_attach,m.size,m.pop3_uidl
		FROM messages m JOIN accounts a ON a.id=m.account_id ` + join
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY m.date DESC, m.id DESC LIMIT ? OFFSET ?"
	args = append(args, o.Limit, o.Offset)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Message
	for rows.Next() {
		var m Message
		var date int64
		var seen, flagged, attach int
		if err := rows.Scan(&m.ID, &m.AccountID, &m.AccountMail, &m.Folder, &m.UID, &m.MessageID, &m.Subject, &m.From, &m.FromName, &m.FromEmail, &m.To, &date, &m.Snippet, &seen, &flagged, &attach, &m.Size, &m.POP3UIDL); err != nil {
			return nil, err
		}
		m.Date = time.Unix(date, 0)
		m.Seen, m.Flagged, m.HasAttach = seen == 1, flagged == 1, attach == 1
		out = append(out, &m)
	}
	return out, rows.Err()
}

func (s *Store) GetMessage(id int64) (*Message, error) {
	var m Message
	var date int64
	var seen, flagged, deleted, attach int
	err := s.db.QueryRow(`SELECT m.id,m.account_id,a.email,m.folder,m.uid,m.message_id,m.subject,m.from_addr,m.from_name,m.from_email,m.to_addr,m.date,m.snippet,m.body_text,m.body_html,m.seen,m.flagged,m.deleted,m.has_attach,m.size,m.pop3_uidl
		FROM messages m JOIN accounts a ON a.id=m.account_id WHERE m.id=?`, id).
		Scan(&m.ID, &m.AccountID, &m.AccountMail, &m.Folder, &m.UID, &m.MessageID, &m.Subject, &m.From, &m.FromName, &m.FromEmail, &m.To, &date, &m.Snippet, &m.BodyText, &m.BodyHTML, &seen, &flagged, &deleted, &attach, &m.Size, &m.POP3UIDL)
	if err != nil {
		return nil, err
	}
	m.Date = time.Unix(date, 0)
	m.Seen, m.Flagged, m.Deleted, m.HasAttach = seen == 1, flagged == 1, deleted == 1, attach == 1
	m.Attachments, _ = s.ListAttachments(m.ID)
	return &m, nil
}

func (s *Store) SetMessageSeen(id int64, seen bool) error {
	_, err := s.db.Exec(`UPDATE messages SET seen=? WHERE id=?`, b2i(seen), id)
	return err
}

func (s *Store) SetMessageFlagged(id int64, flagged bool) error {
	_, err := s.db.Exec(`UPDATE messages SET flagged=? WHERE id=?`, b2i(flagged), id)
	return err
}

func (s *Store) SetMessageDeleted(id int64, deleted bool) error {
	_, err := s.db.Exec(`UPDATE messages SET deleted=? WHERE id=?`, b2i(deleted), id)
	return err
}

// DeleteMessageRow removes the local row (attachments cascade).
// Used after a server-side move/expunge where the destination UID
// is unknown; the destination folder resync re-creates the row.
func (s *Store) DeleteMessageRow(id int64) error {
	_, err := s.db.Exec(`DELETE FROM messages WHERE id=?`, id)
	return err
}

// UpdateMessageFolderUID re-homes a local row after a move whose
// destination UID is known (COPYUID), preserving the local ID.
func (s *Store) UpdateMessageFolderUID(id int64, folder string, uid uint32) error {
	_, err := s.db.Exec(`UPDATE messages SET folder=?, uid=?, deleted=0 WHERE id=?`, folder, uid, id)
	return err
}

// UnreadCount counts unread INBOX mail (aggregate-inbox semantics).
func (s *Store) UnreadCount(accountID int64) (int, error) {
	var n int
	q := `SELECT COUNT(*) FROM messages WHERE seen=0 AND deleted=0 AND folder='INBOX'`
	var err error
	if accountID > 0 {
		err = s.db.QueryRow(q+` AND account_id=?`, accountID).Scan(&n)
	} else {
		err = s.db.QueryRow(q).Scan(&n)
	}
	return n, err
}

// AccountUnreadCounts returns INBOX unread counts keyed by account ID.
func (s *Store) AccountUnreadCounts() (map[int64]int, error) {
	rows, err := s.db.Query(`SELECT account_id, COUNT(*) FROM messages
		WHERE seen=0 AND deleted=0 AND folder='INBOX' GROUP BY account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// MessageCounts returns nav badge counts: total/unread are INBOX-only,
// flagged/attachment span folders except trash/junk. Optionally scoped
// to one account (0 = all).
func (s *Store) MessageCounts(accountID int64) (total, unread, flagged, attach int, err error) {
	scope := ""
	var args []any
	if accountID > 0 {
		scope = " AND account_id=?"
		args = append(args, accountID)
	}
	notTrashJunk := ` AND NOT EXISTS (SELECT 1 FROM folders f
		WHERE f.account_id=messages.account_id AND f.name=messages.folder
		AND f.special_use IN ('trash','junk'))`
	q := `SELECT
		COALESCE(SUM(folder='INBOX'),0),
		COALESCE(SUM(folder='INBOX' AND seen=0),0),
		(SELECT COUNT(*) FROM messages WHERE flagged=1 AND deleted=0` + notTrashJunk + scope + `),
		(SELECT COUNT(*) FROM messages WHERE has_attach=1 AND deleted=0` + notTrashJunk + scope + `)
		FROM messages WHERE deleted=0` + scope
	// args order: flagged scope, attach scope, outer scope
	var full []any
	full = append(full, args...)
	full = append(full, args...)
	full = append(full, args...)
	err = s.db.QueryRow(q, full...).Scan(&total, &unread, &flagged, &attach)
	return
}

// --- MCP tokens ---
//
// Permissions are fine-grained strings stored comma-separated:
//   mail:read     list/search/read messages, folders, attachments
//   mail:organize mark read/unread/star, move/archive/delete-to-trash,
//                 trigger sync, create drafts
//   mail:send     send/draft direct sending (high risk)
//   mail:purge    permanently expunge mail (irreversible, high risk;
//                 deliberately NOT implied by mail:send or legacy
//                 scopes, so existing tokens never gain it silently)
// Legacy tokens (pre-v0.3) have empty permissions and a scope of
// read/organize/send; their effective permissions derive from scope.

const (
	PermMailRead     = "mail:read"
	PermMailOrganize = "mail:organize"
	PermMailSend     = "mail:send"
	PermMailPurge    = "mail:purge"
	// PermContactsRead gates MCP address-book reads. Like mail:purge
	// it is never implied by mail permissions or legacy scopes, so
	// existing tokens do not gain it silently on upgrade.
	PermContactsRead = "contacts:read"
)

// ScopePermissions maps a legacy scope to its permission set.
func ScopePermissions(scope string) []string {
	switch scope {
	case "read":
		return []string{PermMailRead}
	case "organize":
		return []string{PermMailRead, PermMailOrganize}
	case "send":
		return []string{PermMailRead, PermMailOrganize, PermMailSend}
	case "purge":
		return []string{PermMailRead, PermMailOrganize, PermMailSend, PermMailPurge}
	}
	return nil
}

// PermissionsScope derives the legacy scope label from permissions
// (kept in the scope column for display/back-compat).
func PermissionsScope(perms []string) string {
	has := map[string]bool{}
	for _, p := range perms {
		has[p] = true
	}
	switch {
	case has[PermMailPurge]:
		return "purge"
	case has[PermMailSend]:
		return "send"
	case has[PermMailOrganize]:
		return "organize"
	default:
		return "read"
	}
}

func (s *Store) CreateMCPToken(name, tokenHash, scope string) error {
	return s.CreateMCPTokenWithPermissions(name, tokenHash, ScopePermissions(scope))
}

func (s *Store) CreateMCPTokenWithPermissions(name, tokenHash string, perms []string) error {
	_, err := s.db.Exec(`INSERT INTO mcp_tokens(name,token_hash,scope,permissions,created_at) VALUES(?,?,?,?,?)`,
		name, tokenHash, PermissionsScope(perms), strings.Join(perms, ","), time.Now().Unix())
	return err
}

func (s *Store) MCPTokenScope(tokenHash string) (string, bool) {
	var scope string
	err := s.db.QueryRow(`SELECT scope FROM mcp_tokens WHERE token_hash=?`, tokenHash).Scan(&scope)
	return scope, err == nil
}

// MCPTokenPermissions resolves a token hash to its effective permission
// set and records last-used time. ok=false when the token is unknown.
func (s *Store) MCPTokenPermissions(tokenHash string) (perms []string, ok bool) {
	var scope, stored string
	err := s.db.QueryRow(`SELECT scope, permissions FROM mcp_tokens WHERE token_hash=?`, tokenHash).Scan(&scope, &stored)
	if err != nil {
		return nil, false
	}
	s.db.Exec(`UPDATE mcp_tokens SET last_used_at=? WHERE token_hash=?`, time.Now().Unix(), tokenHash)
	if strings.TrimSpace(stored) != "" {
		for _, p := range strings.Split(stored, ",") {
			if p = strings.TrimSpace(p); p != "" {
				perms = append(perms, p)
			}
		}
		return perms, true
	}
	return ScopePermissions(scope), true
}

type MCPTokenInfo struct {
	ID          int64
	Name        string
	Scope       string
	Permissions []string
	CreatedAt   time.Time
	LastUsedAt  *time.Time
}

func (s *Store) ListMCPTokens() ([]MCPTokenInfo, error) {
	rows, err := s.db.Query(`SELECT id,name,scope,permissions,created_at,last_used_at FROM mcp_tokens ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPTokenInfo
	for rows.Next() {
		var t MCPTokenInfo
		var stored string
		var created int64
		var lastUsed sql.NullInt64
		if err := rows.Scan(&t.ID, &t.Name, &t.Scope, &stored, &created, &lastUsed); err != nil {
			return nil, err
		}
		t.CreatedAt = time.Unix(created, 0)
		if lastUsed.Valid {
			lu := time.Unix(lastUsed.Int64, 0)
			t.LastUsedAt = &lu
		}
		if strings.TrimSpace(stored) != "" {
			t.Permissions = strings.Split(stored, ",")
		} else {
			t.Permissions = ScopePermissions(t.Scope)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteMCPToken(id int64) error {
	_, err := s.db.Exec(`DELETE FROM mcp_tokens WHERE id=?`, id)
	return err
}

// migrateV7 (v0.7.0): inbox classification rules (+ failure log) and
// the address book. Purely additive; existing accounts, messages,
// tokens (which do NOT gain contacts:read), drafts and sent records
// are untouched.
func (s *Store) migrateV7() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS rules(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			sort_order INTEGER NOT NULL DEFAULT 0,
			match_mode TEXT NOT NULL DEFAULT 'all',
			conditions TEXT NOT NULL DEFAULT '[]',
			actions TEXT NOT NULL DEFAULT '[]',
			hit_count INTEGER NOT NULL DEFAULT 0,
			last_hit_at INTEGER,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS rule_logs(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			rule_id INTEGER NOT NULL,
			message_id INTEGER NOT NULL DEFAULT 0,
			account_id INTEGER NOT NULL DEFAULT 0,
			action TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS contacts(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL UNIQUE,
			note TEXT NOT NULL DEFAULT '',
			group_name TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'manual',
			frequency INTEGER NOT NULL DEFAULT 0,
			last_contact_at INTEGER,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_contacts_group ON contacts(group_name)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate v7: %w", err)
		}
	}
	if v, ok := s.GetSetting("schema_version"); ok && v >= "7" {
		return nil
	}
	return s.SetSetting("schema_version", "7")
}
