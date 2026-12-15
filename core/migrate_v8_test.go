package core

import "testing"

// TestMigrateV7ToV8 rolls a populated database back to the v0.7
// shape (no saved_searches) and verifies the upgrade preserves
// accounts/messages/tokens/rules/contacts and enables saved search.
func TestMigrateV7ToV8(t *testing.T) {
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
		Email: "me@qq.com", Provider: "qq", IMAPHost: "imap.qq.com",
		AuthCode: "secret-code", HistoryRange: History90d,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(store)
	seedLocal(t, svc, acct, "INBOX", 7, "升级前邮件")
	store.db.Exec(`UPDATE accounts SET last_uid=42 WHERE id=?`, acct.ID)
	if err := store.CreateMCPTokenWithPermissions("muse", "hash-v7",
		[]string{PermMailRead, PermMailOrganize}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveContact(&Contact{Name: "Alice", Email: "alice@x.com"}); err != nil {
		t.Fatal(err)
	}
	store.SetSetting("ui_theme", "dark")

	// Roll back to v0.7 shape.
	if _, err := store.db.Exec(`DROP TABLE saved_searches`); err != nil {
		t.Fatal(err)
	}
	store.SetSetting("schema_version", "7")
	store.Close()

	store2, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if v := store2.GetSettingDefault("schema_version", ""); v != "9" {
		t.Errorf("schema_version = %q, want 9", v)
	}
	accounts, err := store2.ListAccounts()
	if err != nil || len(accounts) != 1 || accounts[0].LastUID != 42 {
		t.Errorf("accounts after migrate = %+v, %v", accounts, err)
	}
	msgs, err := store2.ListMessages(ListOptions{Query: "升级前", Limit: 10})
	if err != nil || len(msgs) != 1 {
		t.Errorf("messages after migrate = %d, %v", len(msgs), err)
	}
	if perms, ok := store2.MCPTokenPermissions("hash-v7"); !ok || len(perms) != 2 {
		t.Errorf("token after migrate = %v, %v", perms, ok)
	}
	if contacts, err := store2.ListContacts("", ""); err != nil || len(contacts) != 1 {
		t.Errorf("contacts after migrate = %v, %v", contacts, err)
	}
	if theme := store2.GetSettingDefault("ui_theme", ""); theme != "dark" {
		t.Errorf("settings after migrate theme = %q", theme)
	}
	// Saved search works on the migrated DB.
	if _, err := store2.SaveSavedSearch("升级搜索", "subject:升级前"); err != nil {
		t.Fatal(err)
	}
	if list, _ := store2.ListSavedSearches(); len(list) != 1 {
		t.Errorf("saved searches = %d", len(list))
	}
}
