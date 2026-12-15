package core

import (
	"strings"
	"testing"
	"time"
)

// inputFromAccount rebuilds an edit-form input preserving identity,
// so tests can change only the history range via UpdateAccount.
func inputFromAccount(a *Account, hr HistoryRange) AccountInput {
	idle := a.IdleEnabled
	return AccountInput{
		Email: a.Email, DisplayName: a.DisplayName, Provider: a.Provider,
		Protocol: a.Protocol, IMAPHost: a.IMAPHost, IMAPPort: a.IMAPPort,
		IMAPSecurity: a.IMAPSecurity, IdleEnabled: &idle,
		POP3Host: a.POP3Host, POP3Port: a.POP3Port, POP3Security: a.POP3Security,
		POP3DeletePolicy: a.POP3DeletePolicy,
		SMTPHost:         a.SMTPHost, SMTPPort: a.SMTPPort, SMTPSecurity: a.SMTPSecurity,
		SyncIntervalMin: a.SyncIntervalMin, Signature: a.Signature,
		DefaultBCC: a.DefaultBCC, HistoryRange: hr,
	}
}

func TestHistoryRangeRank(t *testing.T) {
	if !HistoryAll.WiderThan(History90d) || !History90d.WiderThan(History30d) ||
		!History30d.WiderThan(HistoryNew) || History30d.WiderThan(History90d) ||
		HistoryAll.WiderThan(HistoryAll) || HistoryRange("bogus").Valid() {
		t.Error("history range ordering wrong")
	}
}

// Widening an IMAP account backfills older mail without duplicating
// what is already stored; narrowing afterwards deletes nothing.
func TestIMAPHistoryWidenBackfillAndShrink(t *testing.T) {
	svc, fs, acct := setupOrganize(t, true)
	// Account was added with a 30d range; only the recent mail (uid 8)
	// is stored locally and the cursor sits at 8.
	svc.Store.db.Exec(`UPDATE accounts SET history_range='30d', last_uid=8 WHERE id=?`, acct.ID)
	fs.addMsg("INBOX", 7, "old mail")
	fs.addMsg("INBOX", 8, "recent mail")
	fs.addMsg("INBOX", 9, "new mail")
	seedLocal(t, svc, acct, "INBOX", 8, "recent mail")
	svc.Store.db.Exec(`INSERT OR IGNORE INTO folders(account_id,name,display_name,special_use,last_uid)
		VALUES(?,'INBOX','INBOX','inbox',8)`, acct.ID)
	svc.Store.db.Exec(`UPDATE folders SET last_uid=8 WHERE account_id=? AND name='INBOX'`, acct.ID)

	acct, _ = svc.Store.GetAccount(acct.ID)
	updated, err := svc.Store.UpdateAccount(acct.ID, inputFromAccount(acct, HistoryAll))
	if err != nil {
		t.Fatal(err)
	}
	if !updated.HistoryBackfill || updated.LastUID != 0 {
		t.Fatalf("widen did not arm backfill: %+v", updated)
	}
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true, Limit: 200})
	if len(msgs) != 3 {
		t.Fatalf("inbox=%d want 3 (old backfilled, recent deduped, new fetched)", len(msgs))
	}
	subjects := map[string]int{}
	for _, m := range msgs {
		subjects[m.Subject]++
	}
	for _, want := range []string{"old mail", "recent mail", "new mail"} {
		if subjects[want] != 1 {
			t.Errorf("subject %q count=%d want 1", want, subjects[want])
		}
	}
	if a, _ := svc.Store.GetAccount(acct.ID); a.LastUID != 9 {
		t.Errorf("cursor=%d want 9", a.LastUID)
	}
	// The backfill searched the full window, not just UID 9:*.
	foundAll := false
	for _, cmd := range fs.commands {
		if strings.Contains(cmd, "SEARCH ALL") {
			foundAll = true
		}
	}
	if !foundAll {
		t.Error("backfill did not SEARCH ALL")
	}

	// Narrowing back to 30d: nothing local is deleted, sync is a no-op.
	acct, _ = svc.Store.GetAccount(acct.ID)
	if _, err := svc.Store.UpdateAccount(acct.ID, inputFromAccount(acct, History30d)); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true, Limit: 200}); len(msgs) != 3 {
		t.Errorf("after shrink inbox=%d want 3 (no local deletion)", len(msgs))
	}
}

// POP3: widening after a "new only" baseline backfills the baselined
// mail, but mail that was downloaded and then deleted locally must
// not resurrect.
func TestPOP3HistoryWidenAfterBaseline(t *testing.T) {
	svc, fp, acct := setupPOP3(t, HistoryNew, POP3DeleteNever)
	fp.add("base-1", "before setup", time.Now().AddDate(0, 0, -10))
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	fp.add("after-1", "after setup", time.Now())
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 1 {
		t.Fatalf("inbox=%d want 1", n)
	}
	// Delete the downloaded mail locally (row gone, UIDL remembered
	// as downloaded).
	msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true})
	svc.Store.DeleteMessageRow(msgs[0].ID)

	acct, _ = svc.Store.GetAccount(acct.ID)
	if _, err := svc.Store.UpdateAccount(acct.ID, inputFromAccount(acct, HistoryAll)); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	msgs, _ = svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true, Limit: 200})
	if len(msgs) != 1 || msgs[0].Subject != "before setup" {
		t.Fatalf("after widen inbox=%v want only backfilled [before setup] (downloaded must not resurrect)", msgs)
	}
}

// POP3: mail filtered out by a 30d range backfills when widened to
// 90d; narrowing again deletes nothing.
func TestPOP3HistoryWidenAfterFilterAndShrink(t *testing.T) {
	svc, fp, acct := setupPOP3(t, History30d, POP3DeleteNever)
	fp.add("mid-1", "sixty days old", time.Now().AddDate(0, 0, -60))
	fp.add("new-1", "recent", time.Now())
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 1 {
		t.Fatalf("inbox=%d want 1 (30d filter)", n)
	}
	acct, _ = svc.Store.GetAccount(acct.ID)
	if _, err := svc.Store.UpdateAccount(acct.ID, inputFromAccount(acct, History90d)); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 2 {
		t.Fatalf("after widen inbox=%d want 2", n)
	}
	acct, _ = svc.Store.GetAccount(acct.ID)
	if _, err := svc.Store.UpdateAccount(acct.ID, inputFromAccount(acct, History30d)); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 2 {
		t.Errorf("after shrink inbox=%d want 2 (no local deletion)", n)
	}
}
