package core

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func pop3Service(t *testing.T) (*Service, *Account) {
	t.Helper()
	dir := t.TempDir()
	vault, err := OpenVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	acct, err := store.CreateAccountFull(AccountInput{
		Email: "me@qq.com", Provider: "qq", Protocol: ProtocolPOP3,
		POP3Host: "pop.qq.com", AuthCode: "x", HistoryRange: HistoryAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.EnsureLocalFolders(acct.ID)
	return NewService(store), acct
}

func seedMsg(t *testing.T, svc *Service, acct *Account, uid uint32, subject, from, body string, attach bool) *Message {
	t.Helper()
	m := &Message{AccountID: acct.ID, Folder: "INBOX", UID: uid, Subject: subject,
		From: from, BodyText: body, Date: time.Now(), HasAttach: attach}
	if err := svc.Store.UpsertMessage(m); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Store.GetMessage(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRuleMatchModes(t *testing.T) {
	m := &Message{AccountID: 3, Subject: "您的验证码是 123456", From: "Bank <notice@bank.com>",
		FromName: "Bank", FromEmail: "notice@bank.com", BodyText: "账单已出", HasAttach: true}
	all := &Rule{MatchMode: RuleMatchAll, Conditions: []RuleCondition{
		{CondSubjectContains, "验证码"}, {CondFromEquals, "NOTICE@bank.com"},
		{CondAccountID, "3"}, {CondHasAttachment, "1"},
	}}
	if !MatchRule(all, m) {
		t.Error("all-mode should match")
	}
	all.Conditions = append(all.Conditions, RuleCondition{CondBodyContains, "不存在"})
	if MatchRule(all, m) {
		t.Error("all-mode with failing condition matched")
	}
	anyRule := &Rule{MatchMode: RuleMatchAny, Conditions: []RuleCondition{
		{CondSubjectContains, "发票"}, {CondBodyContains, "账单"},
	}}
	if !MatchRule(anyRule, m) {
		t.Error("any-mode should match on body")
	}
	anyRule.Conditions[1].Value = "不存在"
	if MatchRule(anyRule, m) {
		t.Error("any-mode matched with no condition true")
	}
	// Validation: two terminals rejected, move needs folder.
	bad := &Rule{Name: "x", Conditions: []RuleCondition{{CondSubjectContains, "a"}},
		Actions: []RuleAction{{Type: ActionArchive}, {Type: ActionDelete}}}
	if err := ValidateRule(bad); err == nil {
		t.Error("two terminal actions accepted")
	}
	bad.Actions = []RuleAction{{Type: ActionMove}}
	if err := ValidateRule(bad); err == nil {
		t.Error("move without folder accepted")
	}
}

func TestRulesOnNewMail(t *testing.T) {
	svc, acct := pop3Service(t)
	// Rule 1 (first): promo -> mark read + skip notify + delete.
	if _, err := svc.Store.SaveRule(&Rule{Name: "推广", Enabled: true, MatchMode: RuleMatchAny,
		Conditions: []RuleCondition{{CondSubjectContains, "优惠"}},
		Actions:    []RuleAction{{Type: ActionMarkRead}, {Type: ActionSkipNotify}, {Type: ActionDelete}}}); err != nil {
		t.Fatal(err)
	}
	// Rule 2: everything from bank -> star (must not see promo mail
	// already deleted by rule 1, must star the bill).
	if _, err := svc.Store.SaveRule(&Rule{Name: "银行星标", Enabled: true, MatchMode: RuleMatchAll,
		Conditions: []RuleCondition{{CondFromContains, "bank.com"}},
		Actions:    []RuleAction{{Type: ActionStar}}}); err != nil {
		t.Fatal(err)
	}
	// Disabled rule never runs.
	if _, err := svc.Store.SaveRule(&Rule{Name: "停用", Enabled: false, MatchMode: RuleMatchAll,
		Conditions: []RuleCondition{{CondSubjectContains, "账单"}},
		Actions:    []RuleAction{{Type: ActionMarkRead}}}); err != nil {
		t.Fatal(err)
	}

	promo := seedMsg(t, svc, acct, 1, "大优惠来了", "Bank <notice@bank.com>", "促销", false)
	bill := seedMsg(t, svc, acct, 2, "本月账单", "Bank <notice@bank.com>", "应还", false)
	plain := seedMsg(t, svc, acct, 3, "你好", "张三 <z@x.com>", "hi", false)

	notify := svc.ApplyRulesToNewMail(acct, []*Message{promo, bill, plain})
	if len(notify) != 2 {
		t.Fatalf("notify=%d want 2 (promo skip_notify)", len(notify))
	}
	pm, _ := svc.Store.GetMessage(promo.ID)
	if pm.Folder != "Trash" || !pm.Seen {
		t.Errorf("promo after rules: folder=%q seen=%v", pm.Folder, pm.Seen)
	}
	if pm.Flagged {
		t.Error("promo starred by later rule despite terminal delete")
	}
	bm, _ := svc.Store.GetMessage(bill.ID)
	if !bm.Flagged {
		t.Error("bill not starred")
	}
	if bm.Seen {
		t.Error("disabled rule marked bill read")
	}
	rules, _ := svc.Store.ListRules()
	if rules[0].HitCount != 1 || rules[0].LastHitAt == nil {
		t.Errorf("rule1 hits=%d last=%v", rules[0].HitCount, rules[0].LastHitAt)
	}
	if rules[1].HitCount != 1 {
		t.Errorf("rule2 hits=%d want 1 (only bill)", rules[1].HitCount)
	}
	// Sorting: move rule2 up, order flips.
	if err := svc.Store.MoveRule(rules[1].ID, -1); err != nil {
		t.Fatal(err)
	}
	rules, _ = svc.Store.ListRules()
	if rules[0].Name != "银行星标" {
		t.Errorf("after move up first=%q", rules[0].Name)
	}
}

func TestRuleManualApplyAndTemplates(t *testing.T) {
	svc, acct := pop3Service(t)
	seedMsg(t, svc, acct, 1, "您的验证码 8888", "系统 <sys@x.com>", "", false)
	seedMsg(t, svc, acct, 2, "普通邮件", "张三 <z@x.com>", "", false)
	rule, err := svc.Store.AddRuleTemplate("verify-code")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.AddRuleTemplate("verify-code"); err == nil {
		t.Error("duplicate template accepted")
	}
	// Existing mail untouched until manual run.
	msgs, _ := svc.Store.ListMessages(ListOptions{InboxOnly: true})
	for _, m := range msgs {
		if m.Flagged {
			t.Fatal("template retroactively starred existing mail")
		}
	}
	report, err := svc.ApplyRuleToExisting(rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if report.Scanned != 2 || report.Matched != 1 || report.Failed != 0 {
		t.Errorf("report=%+v", report)
	}
	msgs, _ = svc.Store.ListMessages(ListOptions{InboxOnly: true, FlaggedOnly: true})
	if len(msgs) != 1 {
		t.Errorf("flagged=%d want 1", len(msgs))
	}
}

func TestRuleFailureLogged(t *testing.T) {
	svc, fs, acct := setupOrganize(t, true)
	fs.addFolder("Trash", `\Trash`)
	fs.addMsg("INBOX", 7, "promo")
	c, _ := svc.connect(acct)
	infos, _ := c.ListFolderInfos()
	c.Close()
	svc.Store.UpsertFolders(acct.ID, infos)
	m := seedMsg(t, svc, acct, 7, "优惠 promo", "S <s@x.com>", "", false)
	// Move to a folder that does not exist: action fails, logged,
	// message stays, notification still goes out.
	if _, err := svc.Store.SaveRule(&Rule{Name: "坏移动", Enabled: true, MatchMode: RuleMatchAll,
		Conditions: []RuleCondition{{CondSubjectContains, "优惠"}},
		Actions:    []RuleAction{{Type: ActionMove, Folder: "不存在的文件夹"}}}); err != nil {
		t.Fatal(err)
	}
	notify := svc.ApplyRulesToNewMail(acct, []*Message{m})
	if len(notify) != 1 {
		t.Errorf("notify=%d want 1 despite rule failure", len(notify))
	}
	logs, err := svc.Store.ListRuleLogs(10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs=%v err=%v", logs, err)
	}
	if logs[0].RuleName != "坏移动" || logs[0].Action != ActionMove || logs[0].Error == "" {
		t.Errorf("log=%+v", logs[0])
	}
	if got, _ := svc.Store.GetMessage(m.ID); got.Folder != "INBOX" {
		t.Errorf("message moved despite failure: %q", got.Folder)
	}
}

func TestContactsCRUDAndCSV(t *testing.T) {
	svc, _ := pop3Service(t)
	st := svc.Store
	c, err := st.SaveContact(&Contact{Name: "张三", Email: "ZhangSan@X.com", Group: "同事", Note: "产品"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Email != "zhangsan@x.com" {
		t.Errorf("email not normalized: %q", c.Email)
	}
	if _, err := st.SaveContact(&Contact{Name: "dup", Email: "zhangsan@x.com"}); err == nil {
		t.Error("duplicate email accepted")
	}
	c.Note = "产品经理"
	if _, err := st.SaveContact(c); err != nil {
		t.Fatal(err)
	}
	found, _ := st.SearchContacts("产品", 10)
	if len(found) != 1 {
		t.Errorf("search=%d", len(found))
	}
	groups, _ := st.ContactGroups()
	if len(groups) != 1 || groups[0] != "同事" {
		t.Errorf("groups=%v", groups)
	}
	// CSV export -> import into the same store updates, bad rows skip.
	var buf bytes.Buffer
	if err := st.ExportContactsCSV(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "zhangsan@x.com") {
		t.Errorf("export missing contact: %q", buf.String())
	}
	report, err := st.ImportContactsCSV(strings.NewReader(
		"姓名,邮箱,备注,分组\n李四,lisi@x.com,朋友,家人\n张三,zhangsan@x.com,新备注,\n坏行,not-an-email,,\n"))
	if err != nil {
		t.Fatal(err)
	}
	if report.Added != 1 || report.Updated != 1 || report.Skipped != 1 {
		t.Errorf("import report=%+v", report)
	}
	zhang, _ := st.GetContactByEmail("zhangsan@x.com")
	if zhang.Note != "新备注" || zhang.Group != "同事" {
		t.Errorf("import update wrong: %+v", zhang)
	}
	if err := st.DeleteContact(c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetContact(c.ID); err == nil {
		t.Error("deleted contact still present")
	}
}

func TestExtractContacts(t *testing.T) {
	svc, acct := pop3Service(t)
	seedMsg(t, svc, acct, 1, "a", "张三 <zhangsan@x.com>", "", false)
	m2 := seedMsg(t, svc, acct, 2, "b", "张三 <zhangsan@x.com>", "", false)
	_ = m2
	seedMsg(t, svc, acct, 3, "c", "李四 <lisi@x.com>", "", false)
	// Own address as recipient must be excluded; a cc correspondent counts.
	m := &Message{AccountID: acct.ID, Folder: "INBOX", UID: 4, Subject: "d",
		From: "王五 <wangwu@x.com>", To: "me@qq.com, 张三 <zhangsan@x.com>",
		Date: time.Now()}
	if err := svc.Store.UpsertMessage(m); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.SaveSent(&SentMail{AccountID: acct.ID, Source: SentSourceUI,
		To: []string{"lisi@x.com"}, Subject: "re"}); err != nil {
		t.Fatal(err)
	}
	// Pre-existing manual contact keeps note/group, freq refreshes.
	if _, err := svc.Store.SaveContact(&Contact{Name: "", Email: "lisi@x.com", Note: "老朋友", Group: "家人"}); err != nil {
		t.Fatal(err)
	}
	report, err := svc.Store.ExtractContacts(100)
	if err != nil {
		t.Fatal(err)
	}
	if report.Added != 2 || report.Updated != 1 {
		t.Errorf("report=%+v", report)
	}
	if _, err := svc.Store.GetContactByEmail("me@qq.com"); err == nil {
		t.Error("own address extracted as contact")
	}
	zhang, _ := svc.Store.GetContactByEmail("zhangsan@x.com")
	if zhang.Name != "张三" || zhang.Frequency != 3 || zhang.Source != "extracted" {
		t.Errorf("zhang=%+v", zhang)
	}
	li, _ := svc.Store.GetContactByEmail("lisi@x.com")
	if li.Note != "老朋友" || li.Group != "家人" || li.Frequency != 2 {
		t.Errorf("li=%+v", li)
	}
	// Frequency order: zhangsan first.
	contacts, _ := svc.Store.ListContacts("", "")
	if len(contacts) == 0 || contacts[0].Email != "zhangsan@x.com" {
		t.Errorf("order=%v", contacts)
	}
}

func TestMigrateV6ToV7(t *testing.T) {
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
		Email: "me@qq.com", Provider: "qq", IMAPHost: "imap.qq.com", AuthCode: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(store)
	seedMsg(t, svc, acct, 1, "升级前邮件", "S <s@x.com>", "", false)
	// Legacy send-scope token: must NOT gain contacts:read.
	store.db.Exec(`INSERT INTO mcp_tokens(name,token_hash,scope,permissions,created_at)
		VALUES('legacy','hash-legacy','send','',1700000000)`)
	// Roll back to v0.6 shape.
	for _, q := range []string{
		`DROP TABLE rules`, `DROP TABLE rule_logs`, `DROP TABLE contacts`,
	} {
		if _, err := store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	store.SetSetting("schema_version", "6")
	store.Close()

	store2, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if v := store2.GetSettingDefault("schema_version", ""); v != "9" {
		t.Errorf("schema=%q want 9 (migrates through v7 to current)", v)
	}
	if msgs, _ := store2.ListMessages(ListOptions{InboxOnly: true}); len(msgs) != 1 {
		t.Errorf("messages after upgrade=%d", len(msgs))
	}
	perms, ok := store2.MCPTokenPermissions("hash-legacy")
	if !ok {
		t.Fatal("legacy token lost")
	}
	for _, p := range perms {
		if p == PermContactsRead {
			t.Error("legacy token silently gained contacts:read")
		}
	}
	// New tables usable.
	if _, err := store2.SaveRule(&Rule{Name: "r", Enabled: true,
		Conditions: []RuleCondition{{CondSubjectContains, "x"}},
		Actions:    []RuleAction{{Type: ActionStar}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store2.SaveContact(&Contact{Name: "n", Email: "n@x.com"}); err != nil {
		t.Fatal(err)
	}
}
