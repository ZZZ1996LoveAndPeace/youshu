package core

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func backupTestStore(t *testing.T) (*Store, string) {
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
	return store, dir
}

func TestSearchSyntaxParse(t *testing.T) {
	q, err := ParseSearchQuery(`from:alice subject:"月度 账单" is:unread has:attachment after:2026-12-01 before:2026/12/31 account:qq.com folder:inbox 验证码 "exact phrase"`)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.From) != 1 || q.From[0] != "alice" || len(q.Subject) != 1 || q.Subject[0] != "月度 账单" {
		t.Errorf("from/subject = %+v", q)
	}
	if q.Unread == nil || !*q.Unread || !q.HasAttachment {
		t.Errorf("unread/attach = %+v", q)
	}
	if q.After == nil || q.After.Format("2006-01-02") != "2026-12-01" ||
		q.Before == nil || q.Before.Format("2006-01-02") != "2026-12-31" {
		t.Errorf("dates = %+v", q)
	}
	if q.Account != "qq.com" || q.Folder != "inbox" {
		t.Errorf("account/folder = %+v", q)
	}
	if len(q.Terms) != 2 || q.Terms[0] != "验证码" || q.Terms[1] != "exact phrase" {
		t.Errorf("terms = %v", q.Terms)
	}
	// Unknown key:value stays a keyword; bad date errors.
	q2, _ := ParseSearchQuery("http://example.com is:starred")
	if len(q2.Terms) != 1 || q2.Starred == nil || !*q2.Starred {
		t.Errorf("unknown kv = %+v", q2)
	}
	if _, err := ParseSearchQuery("before:2026-13-99"); err == nil {
		t.Error("bad date accepted")
	}
}

func TestSearchExecution(t *testing.T) {
	svc, acct := pop3Service(t)
	other, err := svc.Store.CreateAccountFull(AccountInput{
		Email: "me@gmail.com", Provider: "gmail", Protocol: ProtocolPOP3,
		POP3Host: "pop.gmail.com", AuthCode: "x", HistoryRange: HistoryAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.Store.EnsureLocalFolders(other.ID)
	dec := func(day int) time.Time { return time.Date(2026, 12, day, 10, 0, 0, 0, time.Local) }
	mk := func(a *Account, uid uint32, folder, subject, from, to, body string, date time.Time, seen, flagged, attach bool) {
		m := &Message{AccountID: a.ID, Folder: folder, UID: uid, Subject: subject,
			From: from, To: to, BodyText: body, Date: date, Seen: seen, Flagged: flagged, HasAttach: attach}
		if err := svc.Store.UpsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	mk(acct, 1, "INBOX", "12月账单", "Bank <notice@bank.com>", "me@qq.com", "账单金额 100", dec(5), false, true, true)
	mk(acct, 2, "INBOX", "验证码", "Bank <notice@bank.com>", "me@qq.com", "code 123456", dec(6), true, false, false)
	mk(other, 1, "INBOX", "账单提醒", "Alice <alice@x.com>", "me@gmail.com", "请查收", dec(20), false, false, false)
	mk(acct, 3, "Trash", "旧账单", "Bank <notice@bank.com>", "me@qq.com", "old", dec(2), false, false, false)

	search := func(query string) []*Message {
		msgs, err := svc.Store.ListMessages(ListOptions{Query: query, Limit: 50})
		if err != nil {
			t.Fatalf("search %q: %v", query, err)
		}
		return msgs
	}
	cases := []struct {
		query string
		want  int
	}{
		{"账单", 3}, // keyword across folders incl. trash at store level
		{"from:bank subject:账单", 2},
		{"from:alice", 1},
		{"to:gmail", 1},
		{"is:unread has:attachment", 1},
		{"is:read", 1},
		{"is:starred", 1},
		{"after:2026-12-10", 1},
		{"before:2026-12-06", 2},
		{"after:2026-12-05 before:2026-12-07", 2},
		{"account:qq.com 账单", 2},
		{"account:gmail.com", 1},
		{"folder:inbox 账单", 2},
		{"folder:trash", 1},
		{`"账单金额"`, 1},
		{"from:nobody", 0},
	}
	for _, c := range cases {
		if got := search(c.query); len(got) != c.want {
			t.Errorf("search %q = %d, want %d", c.query, len(got), c.want)
		}
	}
	// LIKE wildcards in keywords are literal, not patterns.
	mk(acct, 9, "INBOX", "折扣 100% 优惠", "Shop <s@shop.com>", "me@qq.com", "", dec(7), false, false, false)
	if got := search("100%"); len(got) != 1 {
		t.Errorf("wildcard search = %d, want 1", len(got))
	}
}

func TestSavedSearchCRUD(t *testing.T) {
	store, _ := backupTestStore(t)
	defer store.Close()
	if _, err := store.SaveSavedSearch("银行未读", "from:bank is:unread"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveSavedSearch("发票", "subject:发票 has:attachment"); err != nil {
		t.Fatal(err)
	}
	// Same name updates in place.
	if _, err := store.SaveSavedSearch("银行未读", "from:bank is:starred"); err != nil {
		t.Fatal(err)
	}
	list, err := store.ListSavedSearches()
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if list[0].Query != "from:bank is:starred" {
		t.Errorf("updated query = %q", list[0].Query)
	}
	if _, err := store.SaveSavedSearch("", "x"); err == nil {
		t.Error("empty name accepted")
	}
	if _, err := store.SaveSavedSearch("bad", "before:nope"); err == nil {
		t.Error("bad query accepted")
	}
	if err := store.DeleteSavedSearch(list[0].ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := store.ListSavedSearches(); len(list) != 1 {
		t.Errorf("after delete = %d", len(list))
	}
}

func TestBackupRestoreRoundtrip(t *testing.T) {
	store, dir := backupTestStore(t)
	acct, err := store.CreateAccountFull(AccountInput{
		Email: "me@qq.com", Provider: "qq", IMAPHost: "imap.qq.com", AuthCode: "secret-code",
		HistoryRange: HistoryAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := &Message{AccountID: acct.ID, Folder: "INBOX", UID: 1, Subject: "备份测试",
		From: "A <a@x.com>", BodyText: "hello", Date: time.Now()}
	if err := store.UpsertMessage(m); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveSavedSearch("测试搜索", "subject:备份"); err != nil {
		t.Fatal(err)
	}
	// Attachment cache file.
	attDir := filepath.Join(dir, "attachments")
	os.MkdirAll(attDir, 0o700)
	os.WriteFile(filepath.Join(attDir, "cached.bin"), []byte("attach-bytes"), 0o600)

	var buf bytes.Buffer
	manifest, err := store.CreateBackup(&buf, true)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.App != "youshu" || manifest.SchemaVersion != CurrentSchemaVersion ||
		manifest.Counts["messages"] != 1 || !manifest.IncludesAttachments {
		t.Errorf("manifest = %+v", manifest)
	}
	// Zip contains manifest + db + attachment, and no master key.
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
		if strings.Contains(f.Name, "master") {
			t.Errorf("backup leaks key material: %s", f.Name)
		}
	}
	for _, want := range []string{"manifest.json", "youshu.db", "attachments/cached.bin"} {
		if !names[want] {
			t.Errorf("backup missing %s (has %v)", want, names)
		}
	}
	backupBytes := buf.Bytes()

	// Mutate current data, then stage restore of the backup.
	m2 := &Message{AccountID: acct.ID, Folder: "INBOX", UID: 2, Subject: "恢复后应消失",
		From: "B <b@x.com>", Date: time.Now()}
	store.UpsertMessage(m2)
	os.Remove(filepath.Join(attDir, "cached.bin"))

	_, preName, err := store.StageRestore(backupBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(preName, "pre-restore-") {
		t.Errorf("pre-restore backup = %q", preName)
	}
	if _, ok := store.PendingRestore(); !ok {
		t.Fatal("pending restore not staged")
	}
	store.Close()

	// Reopen: pending restore applies.
	vault, err := OpenVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	store2, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if _, ok := store2.PendingRestore(); ok {
		t.Error("pending restore not cleared after apply")
	}
	msgs, err := store2.ListMessages(ListOptions{Limit: 50})
	if err != nil || len(msgs) != 1 || msgs[0].Subject != "备份测试" {
		t.Errorf("restored messages = %+v, %v", msgs, err)
	}
	if list, _ := store2.ListSavedSearches(); len(list) != 1 {
		t.Errorf("restored saved searches = %d", len(list))
	}
	if b, err := os.ReadFile(filepath.Join(attDir, "cached.bin")); err != nil || string(b) != "attach-bytes" {
		t.Errorf("attachment cache not restored: %q %v", b, err)
	}
	// Auth code still decrypts (same master.key).
	if code, err := store2.AccountAuthCode(acct.ID); err != nil || code != "secret-code" {
		t.Errorf("auth code after restore = %q, %v", code, err)
	}
	// Pre-restore backup is listed and downloadable.
	backups, _ := store2.ListBackups()
	found := false
	for _, b := range backups {
		if b.Name == preName {
			found = true
		}
	}
	if !found {
		t.Errorf("pre-restore backup not listed: %v", backups)
	}
}

func TestStageRestoreValidation(t *testing.T) {
	store, _ := backupTestStore(t)
	defer store.Close()
	mkZip := func(files map[string]string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, content := range files {
			w, _ := zw.Create(name)
			io.WriteString(w, content)
		}
		zw.Close()
		return buf.Bytes()
	}
	if _, _, err := store.StageRestore([]byte("not a zip")); err == nil {
		t.Error("non-zip accepted")
	}
	if _, _, err := store.StageRestore(mkZip(map[string]string{"youshu.db": "x"})); err == nil {
		t.Error("missing manifest accepted")
	}
	future, _ := json.Marshal(BackupManifest{App: "youshu", Kind: "full", SchemaVersion: 99})
	if _, _, err := store.StageRestore(mkZip(map[string]string{
		"manifest.json": string(future), "youshu.db": "x",
	})); err == nil || !strings.Contains(err.Error(), "更新版本") {
		t.Errorf("future schema: %v", err)
	}
	okManifest, _ := json.Marshal(BackupManifest{App: "youshu", Kind: "full", SchemaVersion: CurrentSchemaVersion})
	if _, _, err := store.StageRestore(mkZip(map[string]string{
		"manifest.json": string(okManifest), "youshu.db": "not sqlite",
	})); err == nil {
		t.Error("corrupt db accepted")
	}
	if _, _, err := store.StageRestore(mkZip(map[string]string{
		"manifest.json": string(okManifest), "../evil": "x", "youshu.db": "x",
	})); err == nil {
		t.Error("path traversal accepted")
	}
	// Nothing staged by failed attempts.
	if _, ok := store.PendingRestore(); ok {
		t.Error("failed restore left pending state")
	}
}

func TestAutoBackupScheduleAndPrune(t *testing.T) {
	store, _ := backupTestStore(t)
	defer store.Close()
	svc := NewService(store)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)

	// Disabled: never runs.
	if ran, err := svc.MaybeAutoBackup(now); ran || err != nil {
		t.Errorf("disabled ran=%v err=%v", ran, err)
	}
	SaveBackupSchedule(store, BackupSchedule{Enabled: true, Interval: "daily", Keep: 2})
	if ran, err := svc.MaybeAutoBackup(now); !ran || err != nil {
		t.Fatalf("first auto backup ran=%v err=%v", ran, err)
	}
	// Not due again same day.
	if ran, _ := svc.MaybeAutoBackup(now.Add(2 * time.Hour)); ran {
		t.Error("ran again before due")
	}
	// Due next day; run a few cycles and check retention = 2 autos.
	for i := 1; i <= 3; i++ {
		// Backup filenames have second resolution; nudge last_at back.
		store.SetSetting("backup_last_at", "0")
		if ran, err := svc.MaybeAutoBackup(now.Add(time.Duration(i) * 24 * time.Hour)); !ran || err != nil {
			t.Fatalf("cycle %d ran=%v err=%v", i, ran, err)
		}
		// Ensure distinct filenames across cycles.
		time.Sleep(1100 * time.Millisecond)
	}
	backups, _ := store.ListBackups()
	autos := 0
	for _, b := range backups {
		if strings.HasPrefix(b.Name, "auto-") {
			autos++
		}
	}
	if autos != 2 {
		t.Errorf("auto backups retained = %d, want 2 (%v)", autos, backups)
	}
	// Manual backups are not pruned.
	if _, _, err := store.BackupToFile("manual", false); err != nil {
		t.Fatal(err)
	}
	store.pruneBackups(1)
	backups, _ = store.ListBackups()
	manual := 0
	for _, b := range backups {
		if strings.HasPrefix(b.Name, "manual-") {
			manual++
		}
	}
	if manual != 1 {
		t.Errorf("manual backup pruned: %v", backups)
	}
	// Delete validates names.
	if err := store.DeleteBackup("../youshu.db"); err == nil {
		t.Error("path traversal delete accepted")
	}
}

func TestAccountExportEML(t *testing.T) {
	svc, fs, acct := setupOrganize(t, true)
	fs.addFolder("Archive", `\HasNoChildren \Archive`)
	fs.addMsg("INBOX", 1, "hello-inbox")
	fs.addMsg("Archive", 5, "hello-archive")
	seedLocal(t, svc, acct, "INBOX", 1, "hello-inbox")
	seedLocal(t, svc, acct, "Archive", 5, "hello-archive")
	// One local-only message the server does not have: reconstructed.
	seedLocal(t, svc, acct, "INBOX", 99, "ghost")

	var progress []int
	res, path, err := svc.exportAccount(acct, func(done, total int) {
		progress = append(progress, done)
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 3 || res.Exported != 3 || len(res.Failures) != 1 || !res.Failures[0].Reconstructed {
		t.Errorf("result = %+v", res)
	}
	if len(progress) != 3 || progress[2] != 3 {
		t.Errorf("progress = %v", progress)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var emlNames []string
	var report string
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, ".eml") {
			emlNames = append(emlNames, f.Name)
			rc, _ := f.Open()
			data, _ := io.ReadAll(rc)
			rc.Close()
			if strings.Contains(f.Name, "hello-inbox") && !strings.Contains(string(data), "body hello-inbox") {
				t.Errorf("inbox eml content = %q", data)
			}
			if strings.Contains(f.Name, "ghost") && !strings.Contains(string(data), "X-YouShu-Reconstructed") {
				t.Errorf("ghost eml not marked reconstructed: %q", data)
			}
		}
		if f.Name == "_export-report.txt" {
			rc, _ := f.Open()
			data, _ := io.ReadAll(rc)
			rc.Close()
			report = string(data)
		}
	}
	if len(emlNames) != 3 {
		t.Errorf("eml files = %v", emlNames)
	}
	// Organized by folder label.
	joined := strings.Join(emlNames, "\n")
	if !strings.Contains(joined, "/INBOX/") && !strings.Contains(joined, "收件箱") {
		t.Errorf("folder organization missing: %v", emlNames)
	}
	if !strings.Contains(report, "ghost") {
		t.Errorf("report missing failure: %q", report)
	}
}
