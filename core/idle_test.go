package core

import (
	"context"
	"testing"
	"time"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// TestIdleWaitEventAndRefresh exercises the raw IDLE protocol:
// server push ends IDLE with event=true, plain timeout returns
// event=false (refresh cycle), connection stays usable afterwards.
func TestIdleWaitEventAndRefresh(t *testing.T) {
	fs := newFakeServer(t, true)
	fs.idleCap = true
	fs.addMsg("INBOX", 1, "hello")
	c, err := fs.dial("", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("me@qq.com", "x"); err != nil {
		t.Fatal(err)
	}
	if !c.HasCap("IDLE") {
		t.Fatal("IDLE capability not parsed")
	}
	if _, err := c.Select("INBOX"); err != nil {
		t.Fatal(err)
	}
	// Timeout refresh path.
	event, err := c.IdleWait(150 * time.Millisecond)
	if err != nil || event {
		t.Fatalf("refresh IdleWait event=%v err=%v", event, err)
	}
	// Push path.
	go func() {
		waitFor(t, "client idling", func() bool { return fs.idlingClients() == 1 })
		fs.pushExists(2)
	}()
	event, err = c.IdleWait(5 * time.Second)
	if err != nil || !event {
		t.Fatalf("push IdleWait event=%v err=%v", event, err)
	}
	// Connection still usable for commands after DONE.
	if _, err := c.UIDSearch("ALL"); err != nil {
		t.Fatalf("command after IDLE: %v", err)
	}
}

// TestIdleWorkerSyncsOnPush: worker connects, catch-up syncs, then a
// server push triggers immediate incremental sync + new-mail event,
// without any polling.
func TestIdleWorkerSyncsOnPush(t *testing.T) {
	svc, fs, acct := setupOrganize(t, true)
	fs.idleCap = true
	fs.addMsg("INBOX", 1, "first")
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	events := make(chan *NewMailEvent, 4)
	unsub := svc.SubscribeNewMail(func(ev *NewMailEvent) { events <- ev })
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartIdleManager(ctx)
	defer svc.StopIdleWorkers()
	waitFor(t, "idle worker listening", func() bool {
		return fs.idlingClients() == 1 &&
			svc.SyncStatusFor(acct).Mode == SyncModeIdle
	})

	fs.addMsg("INBOX", 2, "second")
	fs.pushExists(2)
	waitFor(t, "second message synced via IDLE", func() bool {
		msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true})
		return len(msgs) == 2
	})
	select {
	case ev := <-events:
		if ev.Count != 1 || len(ev.Messages) != 1 || ev.Messages[0].Subject != "second" {
			t.Errorf("event %+v", ev)
		}
		if ev.AccountEmail != acct.Email || ev.Protocol != ProtocolIMAP {
			t.Errorf("event account %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no new-mail event from IDLE sync")
	}
	// Worker re-enters IDLE after the event sync.
	waitFor(t, "worker back in IDLE", func() bool { return fs.idlingClients() == 1 })
	if st := svc.SyncStatusFor(acct); st.LastNewMailAt == nil {
		t.Error("LastNewMailAt not recorded")
	}
	// No duplicate: another push with nothing new syncs nothing.
	fs.pushExists(2)
	time.Sleep(300 * time.Millisecond)
	if msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true}); len(msgs) != 2 {
		t.Errorf("duplicate messages after empty push: %d", len(msgs))
	}
}

// TestIdleUnsupportedFallback: no IDLE capability → status shows
// polling fallback, no IDLE attempted repeatedly.
func TestIdleUnsupportedFallback(t *testing.T) {
	old := idleUnsupportedRetry
	idleUnsupportedRetry = time.Hour
	defer func() { idleUnsupportedRetry = old }()

	svc, fs, acct := setupOrganize(t, true)
	fs.idleCap = false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartIdleManager(ctx)
	defer svc.StopIdleWorkers()
	waitFor(t, "polling fallback status", func() bool {
		st := svc.SyncStatusFor(acct)
		return st.Mode == SyncModePolling && st.Detail != ""
	})
	if fs.idlingClients() != 0 {
		t.Error("client idling despite no capability")
	}
}

// TestIdleDisabledAccount: idle_enabled=false → no worker, polling.
func TestIdleDisabledAccount(t *testing.T) {
	svc, fs, acct := setupOrganize(t, true)
	fs.idleCap = true
	off := false
	upd, err := svc.Store.UpdateAccount(acct.ID, AccountInput{
		Email: acct.Email, Provider: "qq", IMAPHost: "127.0.0.1", IMAPPort: 993,
		IdleEnabled: &off, HistoryRange: HistoryAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	if upd.IdleEnabled {
		t.Fatal("idle still enabled after update")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartIdleManager(ctx)
	defer svc.StopIdleWorkers()
	time.Sleep(300 * time.Millisecond)
	if fs.idlingClients() != 0 {
		t.Error("IDLE worker started for disabled account")
	}
	if st := svc.SyncStatusFor(upd); st.Mode != SyncModePolling {
		t.Errorf("status mode=%q want polling", st.Mode)
	}
}
