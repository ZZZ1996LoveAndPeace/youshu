package core

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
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
	if err := s.migrateV2(); err != nil {
		return err
	}
	if err := s.migrateV3(); err != nil {
		return err
	}
	return s.migrateV4()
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
	if in.Protocol == "" {
		in.Protocol = "imap"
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
	if in.HistoryRange == "" {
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
	res, err := s.db.Exec(`INSERT INTO accounts(email,display_name,provider,protocol,imap_host,imap_port,imap_security,
		smtp_host,smtp_port,smtp_security,sync_interval_min,signature,default_bcc,auth_code_enc,history_range,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Email, in.DisplayName, in.Provider, in.Protocol, in.IMAPHost, in.IMAPPort, in.IMAPSecurity,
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
	_, err = s.db.Exec(`UPDATE accounts SET email=?,display_name=?,provider=?,protocol=?,
		imap_host=?,imap_port=?,imap_security=?,smtp_host=?,smtp_port=?,smtp_security=?,
		sync_interval_min=?,signature=?,default_bcc=?,history_range=?,
		auth_code_enc=CASE WHEN ?<>'' THEN ? ELSE auth_code_enc END,
		last_uid=CASE WHEN email<>? OR imap_host<>? THEN 0 ELSE last_uid END
		WHERE id=?`,
		in.Email, in.DisplayName, in.Provider, in.Protocol,
		in.IMAPHost, in.IMAPPort, in.IMAPSecurity, in.SMTPHost, in.SMTPPort, in.SMTPSecurity,
		in.SyncIntervalMin, in.Signature, in.DefaultBCC, string(in.HistoryRange),
		enc, enc, in.Email, in.IMAPHost, id)
	if err != nil {
		return nil, err
	}
	_ = old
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
	var lastSync sql.NullInt64
	var created int64
	err := row.Scan(&a.ID, &a.Email, &a.DisplayName, &a.Provider, &a.Protocol,
		&a.IMAPHost, &a.IMAPPort, &a.IMAPSecurity, &a.SMTPHost, &a.SMTPPort, &a.SMTPSecurity,
		&a.SyncIntervalMin, &a.Signature, &a.DefaultBCC,
		&hr, &a.LastUID, &lastSync, &a.LastError, &created)
	if err != nil {
		return nil, err
	}
	a.HistoryRange = HistoryRange(hr)
	a.CreatedAt = time.Unix(created, 0)
	if lastSync.Valid {
		t := time.Unix(lastSync.Int64, 0)
		a.LastSyncAt = &t
	}
	return &a, nil
}

const accountCols = `id,email,display_name,provider,protocol,imap_host,imap_port,imap_security,smtp_host,smtp_port,smtp_security,sync_interval_min,signature,default_bcc,history_range,last_uid,last_sync_at,last_error,created_at`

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
	_, err := s.db.Exec(`INSERT INTO messages(account_id,folder,uid,message_id,subject,from_addr,from_name,from_email,to_addr,date,snippet,body_text,body_html,seen,flagged,has_attach,size)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(account_id,folder,uid) DO UPDATE SET
			message_id=excluded.message_id, subject=excluded.subject,
			from_addr=excluded.from_addr, from_name=excluded.from_name,
			from_email=excluded.from_email, to_addr=excluded.to_addr,
			date=CASE WHEN excluded.date>0 THEN excluded.date ELSE messages.date END,
			snippet=excluded.snippet, body_text=excluded.body_text,
			body_html=excluded.body_html, seen=excluded.seen,
			flagged=excluded.flagged, has_attach=excluded.has_attach, size=excluded.size`,
		m.AccountID, m.Folder, m.UID, m.MessageID, m.Subject, m.From, m.FromName, m.FromEmail, m.To, m.Date.Unix(),
		m.Snippet, m.BodyText, m.BodyHTML, b2i(m.Seen), b2i(m.Flagged), b2i(m.HasAttach), m.Size)
	return err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

type ListOptions struct {
	AccountID   int64 // 0 = all
	UnseenOnly  bool
	FlaggedOnly bool
	AttachOnly  bool
	Query       string
	Limit       int
	Offset      int
}

func (s *Store) ListMessages(o ListOptions) ([]*Message, error) {
	if o.Limit <= 0 || o.Limit > 200 {
		o.Limit = 50
	}
	var where []string
	var args []any
	if o.AccountID > 0 {
		where = append(where, "m.account_id=?")
		args = append(args, o.AccountID)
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
		// FTS5 with LIKE fallback handled by caller retry; use LIKE for
		// substring/CJK friendliness in MVP.
		where = append(where, "(m.subject LIKE ? OR m.from_addr LIKE ? OR m.body_text LIKE ?)")
		like := "%" + o.Query + "%"
		args = append(args, like, like, like)
	}
	q := `SELECT m.id,m.account_id,a.email,m.folder,m.uid,m.message_id,m.subject,m.from_addr,m.from_name,m.from_email,m.to_addr,m.date,m.snippet,m.seen,m.flagged,m.has_attach,m.size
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
		if err := rows.Scan(&m.ID, &m.AccountID, &m.AccountMail, &m.Folder, &m.UID, &m.MessageID, &m.Subject, &m.From, &m.FromName, &m.FromEmail, &m.To, &date, &m.Snippet, &seen, &flagged, &attach, &m.Size); err != nil {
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
	var seen, flagged, attach int
	err := s.db.QueryRow(`SELECT m.id,m.account_id,a.email,m.folder,m.uid,m.message_id,m.subject,m.from_addr,m.from_name,m.from_email,m.to_addr,m.date,m.snippet,m.body_text,m.body_html,m.seen,m.flagged,m.has_attach,m.size
		FROM messages m JOIN accounts a ON a.id=m.account_id WHERE m.id=?`, id).
		Scan(&m.ID, &m.AccountID, &m.AccountMail, &m.Folder, &m.UID, &m.MessageID, &m.Subject, &m.From, &m.FromName, &m.FromEmail, &m.To, &date, &m.Snippet, &m.BodyText, &m.BodyHTML, &seen, &flagged, &attach, &m.Size)
	if err != nil {
		return nil, err
	}
	m.Date = time.Unix(date, 0)
	m.Seen, m.Flagged, m.HasAttach = seen == 1, flagged == 1, attach == 1
	return &m, nil
}

func (s *Store) SetMessageSeen(id int64, seen bool) error {
	_, err := s.db.Exec(`UPDATE messages SET seen=? WHERE id=?`, b2i(seen), id)
	return err
}

func (s *Store) UnreadCount(accountID int64) (int, error) {
	var n int
	q := `SELECT COUNT(*) FROM messages WHERE seen=0`
	var err error
	if accountID > 0 {
		err = s.db.QueryRow(q+` AND account_id=?`, accountID).Scan(&n)
	} else {
		err = s.db.QueryRow(q).Scan(&n)
	}
	return n, err
}

// AccountUnreadCounts returns unread counts keyed by account ID.
func (s *Store) AccountUnreadCounts() (map[int64]int, error) {
	rows, err := s.db.Query(`SELECT account_id, COUNT(*) FROM messages WHERE seen=0 GROUP BY account_id`)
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

// MessageCounts returns total/unread/flagged/attachment counts, optionally
// scoped to one account (0 = all).
func (s *Store) MessageCounts(accountID int64) (total, unread, flagged, attach int, err error) {
	q := `SELECT COUNT(*), COALESCE(SUM(seen=0),0), COALESCE(SUM(flagged=1),0), COALESCE(SUM(has_attach=1),0) FROM messages`
	if accountID > 0 {
		err = s.db.QueryRow(q+` WHERE account_id=?`, accountID).Scan(&total, &unread, &flagged, &attach)
	} else {
		err = s.db.QueryRow(q).Scan(&total, &unread, &flagged, &attach)
	}
	return
}

// --- MCP tokens ---
//
// Permissions are fine-grained strings stored comma-separated:
//   mail:read     list/search/read messages
//   mail:organize mark read/unread, trigger sync
//   mail:send     send/draft (high risk; tools land with sending)
// Legacy tokens (pre-v0.3) have empty permissions and a scope of
// read/organize/send; their effective permissions derive from scope.

const (
	PermMailRead     = "mail:read"
	PermMailOrganize = "mail:organize"
	PermMailSend     = "mail:send"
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
