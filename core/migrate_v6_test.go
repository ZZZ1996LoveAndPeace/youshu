package core

import "testing"

// TestMigrateV5ToV6 builds a v0.5-shaped database with real-ish data
// (account, mail, MCP token, draft, sent record) by rolling back the
// v6 additions, then verifies the upgrade preserves everything and
// applies v6 defaults (IDLE on, POP3 preset backfilled, read-only
// delete policy).
func TestMigrateV5ToV6(t *testing.T) {
	dir := t.TempDir()
	vault, err := OpenVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := store.CreateAccountFull(AccountInput{
		Email: "me@163.com", Provider: "163", IMAPHost: "imap.163.com",
		AuthCode: "secret-code", HistoryRange: History90d, Signature: "此致",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(store)
	seedLocal(t, svc, acct, "INBOX", 7, "升级前邮件")
	store.db.Exec(`UPDATE accounts SET last_uid=42, uid_validity=9, last_sync_at=1700000000 WHERE id=?`, acct.ID)
	if err := store.CreateMCPTokenWithPermissions("muse", "hash-v5", []string{PermMailRead, PermMailOrganize}); err != nil {
		t.Fatal(err)
	}
	draft, err := store.SaveDraft(&Draft{AccountID: acct.ID, Source: DraftSourceAI,
		To: []string{"a@x.com"}, Subject: "待审批草稿", Body: "正文"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveSent(&SentMail{AccountID: acct.ID, Source: SentSourceUI,
		To: []string{"b@x.com"}, Subject: "已发送", AppendStatus: "ok: Sent"}); err != nil {
		t.Fatal(err)
	}
	store.SetSetting("ui_theme", "dark")

	// Roll back to a v0.5-shaped schema.
	for _, q := range []string{
		`DROP TABLE pop3_uidls`,
		`DROP INDEX idx_msg_pop3_uidl`,
		`ALTER TABLE accounts DROP COLUMN idle_enabled`,
		`ALTER TABLE accounts DROP COLUMN pop3_host`,
		`ALTER TABLE accounts DROP COLUMN pop3_port`,
		`ALTER TABLE accounts DROP COLUMN pop3_security`,
		`ALTER TABLE accounts DROP COLUMN pop3_delete_policy`,
		`ALTER TABLE accounts DROP COLUMN last_new_mail_at`,
		`ALTER TABLE messages DROP COLUMN pop3_uidl`,
	} {
		if _, err := store.db.Exec(q); err != nil {
			t.Fatalf("rollback %s: %v", q, err)
		}
	}
	store.SetSetting("schema_version", "5")
	store.Close()

	store2, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if v := store2.GetSettingDefault("schema_version", ""); v != "8" {
		t.Errorf("schema=%q want 8", v)
	}
	a, err := store2.GetAccount(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Email != "me@163.com" || a.LastUID != 42 || a.Signature != "此致" || a.LastSyncAt == nil {
		t.Errorf("account not preserved: %+v", a)
	}
	if !a.IdleEnabled {
		t.Error("existing IMAP account should get IDLE on by default")
	}
	if a.POP3Host != "pop.163.com" || a.POP3Port != 995 || a.POP3DeletePolicy != POP3DeleteNever {
		t.Errorf("pop3 backfill: %s:%d policy=%s", a.POP3Host, a.POP3Port, a.POP3DeletePolicy)
	}
	if code, err := store2.AccountAuthCode(acct.ID); err != nil || code != "secret-code" {
		t.Errorf("auth code lost: %q %v", code, err)
	}
	if msgs, _ := store2.ListMessages(ListOptions{InboxOnly: true}); len(msgs) != 1 || msgs[0].Subject != "升级前邮件" {
		t.Errorf("messages after migrate: %+v", msgs)
	}
	if perms, ok := store2.MCPTokenPermissions("hash-v5"); !ok || len(perms) != 2 {
		t.Errorf("token after migrate: %v ok=%v", perms, ok)
	}
	if d, err := store2.GetDraft(draft.ID); err != nil || d.Subject != "待审批草稿" {
		t.Errorf("draft after migrate: %+v %v", d, err)
	}
	if sent, _ := store2.ListSent(10, false); len(sent) != 1 {
		t.Errorf("sent after migrate: %d", len(sent))
	}
	if store2.GetSettingDefault("ui_theme", "") != "dark" {
		t.Error("settings lost")
	}
	// Reopen again: migration is idempotent.
	store2.Close()
	store3, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store3.Close()
	if a, _ := store3.GetAccount(acct.ID); a == nil || a.LastUID != 42 {
		t.Errorf("second reopen account: %+v", a)
	}
}
