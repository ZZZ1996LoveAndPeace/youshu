package core

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// TestMigrateV1ToV2 builds a v0.1-shaped database and verifies the upgrade
// keeps data, backfills sender/snippet, and resets last_uid for resync.
func TestMigrateV1ToV2(t *testing.T) {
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
			from_addr TEXT NOT NULL DEFAULT '',to_addr TEXT NOT NULL DEFAULT '',
			date INTEGER NOT NULL DEFAULT 0,snippet TEXT NOT NULL DEFAULT '',
			body_text TEXT NOT NULL DEFAULT '',body_html TEXT NOT NULL DEFAULT '',
			seen INTEGER NOT NULL DEFAULT 0,flagged INTEGER NOT NULL DEFAULT 0,
			has_attach INTEGER NOT NULL DEFAULT 0,size INTEGER NOT NULL DEFAULT 0,
			UNIQUE(account_id, folder, uid))`,
		`CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE mcp_tokens(id INTEGER PRIMARY KEY AUTOINCREMENT,name TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,scope TEXT NOT NULL,created_at INTEGER NOT NULL)`,
		`INSERT INTO accounts(email,provider,imap_host,auth_code_enc,last_uid,created_at)
			VALUES('a@qq.com','qq','imap.qq.com','enc',42,1700000000)`,
		`INSERT INTO messages(account_id,uid,subject,from_addr,date,snippet,body_html,seen)
			VALUES(1,7,'旧邮件','"QQ邮箱管理员" <10000@qq.com>',1700000000,
			'.clearfix:after{display:block} 正文','<style>.clearfix{}</style><p>真正的正文</p>',0)`,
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

	msgs, err := store.ListMessages(ListOptions{})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("messages after migrate: %v %v", msgs, err)
	}
	m := msgs[0]
	if m.FromName != "QQ邮箱管理员" || m.FromEmail != "10000@qq.com" {
		t.Errorf("backfill from: %q %q", m.FromName, m.FromEmail)
	}
	if m.Snippet != "真正的正文" {
		t.Errorf("backfill snippet: %q", m.Snippet)
	}
	lastUID, _, _ := store.AccountSyncState(1)
	if lastUID != 0 {
		t.Errorf("last_uid should reset for repair resync, got %d", lastUID)
	}
	if n, _ := store.UnreadCount(0); n != 1 {
		t.Errorf("unread: %d", n)
	}
	// Upsert refresh repairs date/metadata without duplicating.
	m.Date = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	m.AccountID, m.Folder, m.UID = 1, "INBOX", 7
	if err := store.UpsertMessage(m); err != nil {
		t.Fatal(err)
	}
	msgs, _ = store.ListMessages(ListOptions{})
	if len(msgs) != 1 || msgs[0].Date.Year() != 2020 {
		t.Errorf("upsert repair: %+v", msgs)
	}
	total, unread, _, _, _ := store.MessageCounts(0)
	if total != 1 || unread != 1 {
		t.Errorf("counts total=%d unread=%d", total, unread)
	}
}
