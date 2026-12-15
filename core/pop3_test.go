package core

import (
	"bufio"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- fake POP3 server ---

type fakePOP3Msg struct {
	uidl string
	raw  string
	gone bool // deleted via DELE+QUIT
}

type fakePOP3 struct {
	mu        sync.Mutex
	msgs      []*fakePOP3Msg
	ln        net.Listener
	deleCount int
	retrCount int
}

func newFakePOP3(t *testing.T) *fakePOP3 {
	t.Helper()
	fp := &fakePOP3{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fp.ln = ln
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go fp.handle(conn)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return fp
}

func (fp *fakePOP3) add(uidl, subject string, date time.Time) {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	raw := fmt.Sprintf("From: S <s@x.com>\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@x.com>\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nbody %s\r\n.line starting with dot\r\n",
		subject, date.Format("Mon, 02 Jan 2006 15:04:05 -0700"), uidl, subject)
	fp.msgs = append(fp.msgs, &fakePOP3Msg{uidl: uidl, raw: raw})
}

func (fp *fakePOP3) alive() int {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	n := 0
	for _, m := range fp.msgs {
		if !m.gone {
			n++
		}
	}
	return n
}

// visible returns non-deleted messages with 1-based numbers.
func (fp *fakePOP3) visible() []*fakePOP3Msg {
	var out []*fakePOP3Msg
	for _, m := range fp.msgs {
		if !m.gone {
			out = append(out, m)
		}
	}
	return out
}

func writeDotStuffed(conn net.Conn, raw string) {
	for _, line := range strings.SplitAfter(raw, "\n") {
		if strings.HasPrefix(line, ".") {
			conn.Write([]byte("."))
		}
		conn.Write([]byte(line))
	}
	if !strings.HasSuffix(raw, "\n") {
		conn.Write([]byte("\r\n"))
	}
	conn.Write([]byte(".\r\n"))
}

func (fp *fakePOP3) handle(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	fmt.Fprintf(conn, "+OK fake pop3 ready\r\n")
	marked := map[int]bool{}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return // dropped: DELE marks cancelled
		}
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		cmd := strings.ToUpper(fields[0])
		fp.mu.Lock()
		vis := fp.visible()
		switch cmd {
		case "USER":
			fmt.Fprintf(conn, "+OK user accepted\r\n")
		case "PASS":
			fmt.Fprintf(conn, "+OK mailbox locked\r\n")
		case "STAT":
			fmt.Fprintf(conn, "+OK %d 0\r\n", len(vis))
		case "UIDL":
			fmt.Fprintf(conn, "+OK\r\n")
			for i, m := range vis {
				fmt.Fprintf(conn, "%d %s\r\n", i+1, m.uidl)
			}
			fmt.Fprintf(conn, ".\r\n")
		case "LIST":
			fmt.Fprintf(conn, "+OK\r\n")
			for i, m := range vis {
				fmt.Fprintf(conn, "%d %d\r\n", i+1, len(m.raw))
			}
			fmt.Fprintf(conn, ".\r\n")
		case "RETR", "TOP":
			num, _ := strconv.Atoi(fields[1])
			if num < 1 || num > len(vis) {
				fmt.Fprintf(conn, "-ERR no such message\r\n")
				break
			}
			if cmd == "RETR" {
				fp.retrCount++
			}
			fmt.Fprintf(conn, "+OK\r\n")
			raw := vis[num-1].raw
			if cmd == "TOP" {
				if i := strings.Index(raw, "\r\n\r\n"); i >= 0 {
					raw = raw[:i+2]
				}
			}
			writeDotStuffed(conn, raw)
		case "DELE":
			num, _ := strconv.Atoi(fields[1])
			marked[num] = true
			fp.deleCount++
			fmt.Fprintf(conn, "+OK marked\r\n")
		case "QUIT":
			for num := range marked {
				if num >= 1 && num <= len(vis) {
					vis[num-1].gone = true
				}
			}
			fmt.Fprintf(conn, "+OK bye\r\n")
			fp.mu.Unlock()
			return
		default:
			fmt.Fprintf(conn, "-ERR unknown\r\n")
		}
		fp.mu.Unlock()
	}
}

func setupPOP3(t *testing.T, hr HistoryRange, policy string) (*Service, *fakePOP3, *Account) {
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
		POP3Host: "127.0.0.1", POP3Port: 995, POP3Security: "ssl",
		POP3DeletePolicy: policy, AuthCode: "x", HistoryRange: hr,
	})
	if err != nil {
		t.Fatal(err)
	}
	fp := newFakePOP3(t)
	_, portStr, _ := net.SplitHostPort(fp.ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	old := dialPOP3
	dialPOP3 = func(host string, p int, security string) (*POP3Client, error) {
		return DialPOP3("127.0.0.1", port, "none")
	}
	t.Cleanup(func() { dialPOP3 = old })
	return NewService(store), fp, acct
}

func inboxCount(t *testing.T, svc *Service, acct *Account) int {
	t.Helper()
	msgs, err := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	return len(msgs)
}

func TestPOP3SyncUIDLDedupAndLocalOrganize(t *testing.T) {
	svc, fp, acct := setupPOP3(t, HistoryAll, POP3DeleteNever)
	now := time.Now()
	fp.add("uidl-1", "one", now)
	fp.add("uidl-2", "two", now)
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 2 {
		t.Fatalf("inbox=%d want 2", n)
	}
	// Second sync: UIDL dedup, nothing re-downloaded.
	retrBefore := fp.retrCount
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 2 {
		t.Fatalf("inbox after resync=%d want 2", n)
	}
	if fp.retrCount != retrBefore {
		t.Errorf("re-downloaded known UIDLs: retr %d -> %d", retrBefore, fp.retrCount)
	}
	// New mail arrives.
	events := make(chan *NewMailEvent, 2)
	unsub := svc.SubscribeNewMail(func(ev *NewMailEvent) { events <- ev })
	defer unsub()
	fp.add("uidl-3", "three", now)
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 3 {
		t.Fatalf("inbox=%d want 3", n)
	}
	select {
	case ev := <-events:
		if ev.Count != 1 || ev.Messages[0].Subject != "three" || ev.Protocol != ProtocolPOP3 {
			t.Errorf("event %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no POP3 new-mail event")
	}
	// Dot-stuffing undone in stored body.
	msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true})
	m, err := svc.Store.GetMessage(msgs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.BodyText, ".line starting with dot") ||
		strings.Contains(m.BodyText, "..line") {
		t.Errorf("dot-stuffing not undone: %q", m.BodyText)
	}
	if m.POP3UIDL == "" {
		t.Error("pop3_uidl not stored")
	}
	// Local organize: read/star/delete/archive never touch server.
	if err := svc.MarkSeen(m.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.MarkFlagged(m.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteMessage(m.ID); err != nil {
		t.Fatal(err)
	}
	m2, _ := svc.Store.GetMessage(m.ID)
	if m2.Folder != "Trash" || !m2.Seen || !m2.Flagged {
		t.Errorf("local organize state: folder=%s seen=%v flagged=%v", m2.Folder, m2.Seen, m2.Flagged)
	}
	// Purge local copy; UIDL remembered, no re-download, server intact.
	if err := svc.PurgeMessage(m.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 2 {
		t.Errorf("inbox after purge+sync=%d want 2 (no re-download)", n)
	}
	if fp.deleCount != 0 || fp.alive() != 3 {
		t.Errorf("server touched in read-only mode: dele=%d alive=%d", fp.deleCount, fp.alive())
	}
	if st := svc.SyncStatusFor(acct); st.Mode != SyncModePOP3 {
		t.Errorf("status mode=%q want pop3", st.Mode)
	}
}

func TestPOP3HistoryRange(t *testing.T) {
	svc, fp, acct := setupPOP3(t, History30d, POP3DeleteNever)
	fp.add("old-1", "ancient", time.Now().AddDate(0, 0, -90))
	fp.add("new-1", "recent", time.Now())
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 1 {
		t.Fatalf("inbox=%d want 1 (30d filter)", n)
	}
	msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true})
	if msgs[0].Subject != "recent" {
		t.Errorf("kept %q want recent", msgs[0].Subject)
	}
	// Old UIDL remembered: resync downloads nothing.
	retrBefore := fp.retrCount
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if fp.retrCount != retrBefore {
		t.Error("history-filtered mail re-downloaded")
	}
}

func TestPOP3HistoryNewBaseline(t *testing.T) {
	svc, fp, acct := setupPOP3(t, HistoryNew, POP3DeleteNever)
	fp.add("base-1", "before setup", time.Now())
	fp.add("base-2", "also before", time.Now())
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 0 {
		t.Fatalf("inbox=%d want 0 (baseline only)", n)
	}
	fp.add("after-1", "after setup", time.Now())
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 1 {
		t.Fatalf("inbox=%d want 1", n)
	}
}

func TestPOP3DeleteAfterDownload(t *testing.T) {
	svc, fp, acct := setupPOP3(t, HistoryAll, POP3DeleteAfterDownload)
	fp.add("del-1", "gone after download", time.Now())
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 1 {
		t.Fatalf("inbox=%d want 1", n)
	}
	if fp.alive() != 0 {
		t.Errorf("server copy not deleted under after_download policy, alive=%d", fp.alive())
	}
	// Resync is a no-op.
	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	if n := inboxCount(t, svc, acct); n != 1 {
		t.Errorf("inbox=%d want 1", n)
	}
}
