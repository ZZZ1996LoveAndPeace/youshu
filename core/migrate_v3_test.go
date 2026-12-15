package core

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// TestMigrateV2ToV3 builds a v0.2-shaped database and verifies the v0.3
// upgrade keeps accounts/messages/tokens, backfills SMTP presets and
// derives legacy token permissions from scope.
func TestMigrateV2ToV3(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "youshu.db"))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE accounts(id INTEGER PRIMARY KEY AUTOINCREMENT,email TEXT NOT NULL UNIQUE,
			provider TEXT NOT NULL,imap_host TEXT NOT NULL,imap_port INTEGER NOT NULL DEFAULT 993,
			auth_code_enc TEXT NOT NULL,history_range TEXT NOT NULL DEFAULT '90d',
			last_uid INTEGER NOT NULL DEFAULT 0,uid_validity INTEGER NOT NULL DEFAULT 0,
			last_sync_at INTEGER,last_error TEXT NOT NULL DEFAULT '',created_at INTEGER NOT NULL)`,
		`CREATE TABLE messages(id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			folder TEXT NOT NULL DEFAULT 'INBOX',uid INTEGER NOT NULL,
			message_id TEXT NOT NULL DEFAULT '',subject TEXT NOT NULL DEFAULT '',
			from_addr TEXT NOT NULL DEFAULT '',from_name TEXT NOT NULL DEFAULT '',
			from_email TEXT NOT NULL DEFAULT '',to_addr TEXT NOT NULL DEFAULT '',
			date INTEGER NOT NULL DEFAULT 0,snippet TEXT NOT NULL DEFAULT '',
			body_text TEXT NOT NULL DEFAULT '',body_html TEXT NOT NULL DEFAULT '',
			seen INTEGER NOT NULL DEFAULT 0,flagged INTEGER NOT NULL DEFAULT 0,
			has_attach INTEGER NOT NULL DEFAULT 0,size INTEGER NOT NULL DEFAULT 0,
			UNIQUE(account_id, folder, uid))`,
		`CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO settings VALUES('schema_version','2')`,
		`CREATE TABLE mcp_tokens(id INTEGER PRIMARY KEY AUTOINCREMENT,name TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,scope TEXT NOT NULL,created_at INTEGER NOT NULL)`,
		`INSERT INTO accounts(email,provider,imap_host,auth_code_enc,last_uid,created_at)
			VALUES('a@qq.com','qq','imap.qq.com','enc',42,1700000000)`,
		`INSERT INTO messages(account_id,uid,subject,from_addr,from_name,from_email,date,seen)
			VALUES(1,7,'旧邮件','S <s@x.com>','S','s@x.com',1700000000,0)`,
		`INSERT INTO mcp_tokens(name,token_hash,scope,created_at) VALUES('muse','hash1','organize',1700000000)`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	vault, err := OpenVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acct, err := store.GetAccount(1)
	if err != nil {
		t.Fatal(err)
	}
	if acct.LastUID != 42 {
		t.Errorf("last_uid must survive v3 migration, got %d", acct.LastUID)
	}
	if acct.Protocol != "imap" || acct.SyncIntervalMin != 5 {
		t.Errorf("defaults: protocol=%q interval=%d", acct.Protocol, acct.SyncIntervalMin)
	}
	if acct.SMTPHost != "smtp.qq.com" || acct.SMTPPort != 465 {
		t.Errorf("smtp backfill: %s:%d", acct.SMTPHost, acct.SMTPPort)
	}
	if msgs, _ := store.ListMessages(ListOptions{}); len(msgs) != 1 {
		t.Errorf("messages after migrate: %d", len(msgs))
	}
	if v := store.GetSettingDefault("schema_version", ""); v != "7" {
		t.Errorf("schema_version=%q", v)
	}

	// Legacy token: permissions derived from scope, last-used recorded.
	perms, ok := store.MCPTokenPermissions("hash1")
	if !ok || len(perms) != 2 || perms[0] != PermMailRead || perms[1] != PermMailOrganize {
		t.Errorf("legacy perms: %v ok=%v", perms, ok)
	}
	tokens, _ := store.ListMCPTokens()
	if len(tokens) != 1 || tokens[0].LastUsedAt == nil {
		t.Errorf("last_used not recorded: %+v", tokens)
	}

	// New fine-grained token + account edit round-trip.
	if err := store.CreateMCPTokenWithPermissions("ro", "hash2", []string{PermMailRead}); err != nil {
		t.Fatal(err)
	}
	if perms, ok := store.MCPTokenPermissions("hash2"); !ok || len(perms) != 1 {
		t.Errorf("new token perms: %v", perms)
	}
	upd, err := store.UpdateAccount(1, AccountInput{
		Email: "a@qq.com", Provider: "qq", DisplayName: "张三",
		SyncIntervalMin: 15, Signature: "此致", DefaultBCC: "b@x.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if upd.DisplayName != "张三" || upd.SyncIntervalMin != 15 || upd.Signature != "此致" || upd.LastUID != 42 {
		t.Errorf("update account: %+v", upd)
	}
}

// TestDiagnoseSteps checks the step structure on failure paths that do
// not need a real server.
func TestDiagnoseSteps(t *testing.T) {
	steps := Diagnose("a@qq.com", "no such host.invalid", 993, "code")
	if len(steps) != 1 || steps[0].Name != "dns" || steps[0].OK {
		t.Errorf("dns failure steps: %+v", steps)
	}
	steps = Diagnose("a@qq.com", "localhost", 1, "")
	if len(steps) != 2 || !steps[0].OK || steps[1].Name != "tls" || steps[1].OK {
		t.Errorf("tls failure steps: %+v", steps)
	}
}
