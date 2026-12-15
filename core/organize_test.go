package core

import (
	"bufio"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- stateful fake IMAP server for organize tests ---

type fakeMsg struct {
	uid   uint32
	raw   string
	flags map[string]bool
	parts map[string]string // section -> transfer-encoded bytes
}

type fakeFolder struct {
	flags   string
	msgs    map[uint32]*fakeMsg
	nextUID uint32
}

type fakeServer struct {
	mu        sync.Mutex
	folders   map[string]*fakeFolder
	moveCap   bool
	uidPlus   bool
	idleCap   bool
	commands  []string
	partFetch int
	ln        net.Listener
	idleConns map[net.Conn]bool
	idleCount int // times a client entered IDLE
}

func newFakeServer(t *testing.T, moveCap bool) *fakeServer {
	t.Helper()
	fs := &fakeServer{folders: map[string]*fakeFolder{}, moveCap: moveCap, uidPlus: true,
		idleConns: map[net.Conn]bool{}}
	fs.addFolder("INBOX", `\HasNoChildren`)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fs.ln = ln
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go fs.handle(conn)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return fs
}

func (fs *fakeServer) addFolder(name, flags string) *fakeFolder {
	f := &fakeFolder{flags: flags, msgs: map[uint32]*fakeMsg{}, nextUID: 100}
	fs.folders[name] = f
	return f
}

func (fs *fakeServer) addMsg(folder string, uid uint32, subject string) *fakeMsg {
	f := fs.folders[folder]
	m := &fakeMsg{uid: uid, flags: map[string]bool{},
		raw: fmt.Sprintf("From: S <s@x.com>\r\nSubject: %s\r\nDate: Mon, 15 Dec 2026 10:00:00 +0800\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nbody %s\r\n", subject, subject)}
	f.msgs[uid] = m
	if uid >= f.nextUID {
		f.nextUID = uid + 1
	}
	return m
}

func (fs *fakeServer) caps() string {
	c := "IMAP4rev1"
	if fs.moveCap {
		c += " MOVE"
	}
	if fs.uidPlus {
		c += " UIDPLUS"
	}
	if fs.idleCap {
		c += " IDLE"
	}
	return c
}

// dial returns a greeted client connected to the fake server.
func (fs *fakeServer) dial(host string, port int) (*IMAPClient, error) {
	conn, err := net.Dial("tcp", fs.ln.Addr().String())
	if err != nil {
		return nil, err
	}
	c := &IMAPClient{conn: conn, r: bufio.NewReader(conn)}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	line, err := c.readLine()
	if err != nil {
		return nil, err
	}
	c.noteCaps(line)
	return c, nil
}

// pushExists simulates a server IDLE push to all idling clients.
func (fs *fakeServer) pushExists(n int) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for conn := range fs.idleConns {
		fmt.Fprintf(conn, "* %d EXISTS\r\n", n)
	}
}

func (fs *fakeServer) idlingClients() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return len(fs.idleConns)
}

func parseQuoted(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		var b strings.Builder
		for i++; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
			}
			if s[i] == '"' {
				break
			}
			b.WriteByte(s[i])
		}
		out = append(out, b.String())
	}
	return out
}

func (fs *fakeServer) handle(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	fmt.Fprintf(conn, "* OK [CAPABILITY %s] fake ready\r\n", fs.caps())
	selected := ""
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		tag, cmd := fields[0], strings.ToUpper(fields[1])
		fs.mu.Lock()
		fs.commands = append(fs.commands, line)
		fs.mu.Unlock()
		switch cmd {
		case "LOGIN", "ID":
			fmt.Fprintf(conn, "%s OK done\r\n", tag)
		case "CAPABILITY":
			fmt.Fprintf(conn, "* CAPABILITY %s\r\n%s OK done\r\n", fs.caps(), tag)
		case "LIST":
			fs.mu.Lock()
			names := make([]string, 0, len(fs.folders))
			for n := range fs.folders {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				fmt.Fprintf(conn, "* LIST (%s) \"/\" %s\r\n", fs.folders[n].flags, quote(n))
			}
			fs.mu.Unlock()
			fmt.Fprintf(conn, "%s OK done\r\n", tag)
		case "SELECT":
			q := parseQuoted(line)
			selected = q[len(q)-1]
			fs.mu.Lock()
			f := fs.folders[selected]
			exists, next := 0, uint32(1)
			if f != nil {
				exists, next = len(f.msgs), f.nextUID
			}
			fs.mu.Unlock()
			if f == nil {
				fmt.Fprintf(conn, "%s NO no such folder\r\n", tag)
				selected = ""
				continue
			}
			fmt.Fprintf(conn, "* %d EXISTS\r\n* OK [UIDVALIDITY 42] ok\r\n* OK [UIDNEXT %d] ok\r\n%s OK [READ-WRITE] done\r\n",
				exists, next, tag)
		case "CREATE":
			q := parseQuoted(line)
			fs.mu.Lock()
			if _, ok := fs.folders[q[len(q)-1]]; ok {
				fs.mu.Unlock()
				fmt.Fprintf(conn, "%s NO already exists\r\n", tag)
				continue
			}
			fs.addFolder(q[len(q)-1], `\HasNoChildren`)
			fs.mu.Unlock()
			fmt.Fprintf(conn, "%s OK done\r\n", tag)
		case "EXPUNGE":
			fs.expunge(selected, nil)
			fmt.Fprintf(conn, "%s OK done\r\n", tag)
		case "UID":
			fs.handleUID(conn, tag, fields, line, selected)
		case "IDLE":
			if !fs.idleCap {
				fmt.Fprintf(conn, "%s NO IDLE not supported\r\n", tag)
				continue
			}
			fs.mu.Lock()
			fs.idleConns[conn] = true
			fs.idleCount++
			fs.mu.Unlock()
			fmt.Fprintf(conn, "+ idling\r\n")
			// Wait for DONE (untagged pushes go out via pushExists).
			for {
				l2, err := r.ReadString('\n')
				if err != nil {
					fs.mu.Lock()
					delete(fs.idleConns, conn)
					fs.mu.Unlock()
					return
				}
				if strings.TrimSpace(l2) == "DONE" {
					break
				}
			}
			fs.mu.Lock()
			delete(fs.idleConns, conn)
			fs.mu.Unlock()
			fmt.Fprintf(conn, "%s OK IDLE terminated\r\n", tag)
		case "LOGOUT":
			fmt.Fprintf(conn, "* BYE bye\r\n%s OK done\r\n", tag)
			return
		default:
			fmt.Fprintf(conn, "%s BAD unknown\r\n", tag)
		}
	}
}

func (fs *fakeServer) expunge(folder string, only []uint32) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	f := fs.folders[folder]
	if f == nil {
		return
	}
	for uid, m := range f.msgs {
		if !m.flags[`\Deleted`] {
			continue
		}
		if only != nil {
			found := false
			for _, u := range only {
				if u == uid {
					found = true
				}
			}
			if !found {
				continue
			}
		}
		delete(f.msgs, uid)
	}
}

func (fs *fakeServer) handleUID(conn net.Conn, tag string, fields []string, line, selected string) {
	if len(fields) < 3 {
		fmt.Fprintf(conn, "%s BAD\r\n", tag)
		return
	}
	sub := strings.ToUpper(fields[2])
	fs.mu.Lock()
	f := fs.folders[selected]
	fs.mu.Unlock()
	switch sub {
	case "SEARCH":
		var uids []uint32
		fs.mu.Lock()
		if f != nil {
			for uid := range f.msgs {
				uids = append(uids, uid)
			}
		}
		fs.mu.Unlock()
		sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
		// UID n:* filter
		if len(fields) > 3 && strings.HasPrefix(fields[3], "UID") == false && strings.Contains(line, "UID ") {
			// criteria "UID 5:*" arrives as fields[3]=UID fields[4]=5:*
		}
		if len(fields) > 4 && strings.HasSuffix(fields[4], ":*") {
			n, _ := strconv.ParseUint(strings.TrimSuffix(fields[4], ":*"), 10, 32)
			var kept []uint32
			for _, u := range uids {
				if uint64(u) >= n {
					kept = append(kept, u)
				}
			}
			uids = kept
		}
		parts := make([]string, len(uids))
		for i, u := range uids {
			parts[i] = strconv.FormatUint(uint64(u), 10)
		}
		fmt.Fprintf(conn, "* SEARCH %s\r\n%s OK done\r\n", strings.Join(parts, " "), tag)
	case "FETCH":
		uids := expandUIDSet(fields[3])
		fs.mu.Lock()
		defer fs.mu.Unlock()
		seq := 0
		for _, uid := range uids {
			seq++
			m := f.msgs[uid]
			if m == nil {
				continue
			}
			var flags []string
			for fl := range m.flags {
				flags = append(flags, fl)
			}
			sort.Strings(flags)
			switch {
			case strings.Contains(line, "BODY.PEEK[]"):
				fmt.Fprintf(conn, "* %d FETCH (UID %d FLAGS (%s) INTERNALDATE \"15-Dec-2026 10:00:00 +0800\" RFC822.SIZE %d BODY[] {%d}\r\n%s)\r\n",
					seq, uid, strings.Join(flags, " "), len(m.raw), len(m.raw), m.raw)
			case strings.Contains(line, "BODY.PEEK["):
				i := strings.Index(line, "BODY.PEEK[")
				part := line[i+len("BODY.PEEK["):]
				part = part[:strings.Index(part, "]")]
				fs.partFetch++
				data := m.parts[part]
				fmt.Fprintf(conn, "* %d FETCH (UID %d BODY[%s] {%d}\r\n%s)\r\n", seq, uid, part, len(data), data)
			default:
				fmt.Fprintf(conn, "* %d FETCH (UID %d FLAGS (%s))\r\n", seq, uid, strings.Join(flags, " "))
			}
		}
		fmt.Fprintf(conn, "%s OK done\r\n", tag)
	case "STORE":
		uids := expandUIDSet(fields[3])
		add := strings.Contains(fields[4], "+FLAGS")
		flag := strings.Trim(fields[5], "()")
		fs.mu.Lock()
		for _, uid := range uids {
			if m := f.msgs[uid]; m != nil {
				if add {
					m.flags[flag] = true
				} else {
					delete(m.flags, flag)
				}
			}
		}
		fs.mu.Unlock()
		fmt.Fprintf(conn, "%s OK done\r\n", tag)
	case "MOVE", "COPY":
		if sub == "MOVE" && !fs.moveCap {
			fmt.Fprintf(conn, "%s BAD unknown command\r\n", tag)
			return
		}
		uids := expandUIDSet(fields[3])
		q := parseQuoted(line)
		destName := q[len(q)-1]
		fs.mu.Lock()
		dest := fs.folders[destName]
		if dest == nil {
			fs.mu.Unlock()
			fmt.Fprintf(conn, "%s NO no dest\r\n", tag)
			return
		}
		var srcSet, dstSet []string
		for _, uid := range uids {
			m := f.msgs[uid]
			if m == nil {
				continue
			}
			newUID := dest.nextUID
			dest.nextUID++
			nm := *m
			nm.uid = newUID
			nm.flags = map[string]bool{}
			for k, v := range m.flags {
				nm.flags[k] = v
			}
			dest.msgs[newUID] = &nm
			srcSet = append(srcSet, strconv.FormatUint(uint64(uid), 10))
			dstSet = append(dstSet, strconv.FormatUint(uint64(newUID), 10))
			if sub == "MOVE" {
				delete(f.msgs, uid)
			}
		}
		fs.mu.Unlock()
		fmt.Fprintf(conn, "%s OK [COPYUID 42 %s %s] done\r\n", tag,
			strings.Join(srcSet, ","), strings.Join(dstSet, ","))
	case "EXPUNGE":
		fs.expunge(selected, expandUIDSet(fields[3]))
		fmt.Fprintf(conn, "%s OK done\r\n", tag)
	default:
		fmt.Fprintf(conn, "%s BAD unknown\r\n", tag)
	}
}

// --- test setup ---

func setupOrganize(t *testing.T, moveCap bool) (*Service, *fakeServer, *Account) {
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
		Email: "me@qq.com", Provider: "qq", IMAPHost: "127.0.0.1", IMAPPort: 993,
		AuthCode: "x", HistoryRange: HistoryAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	fs := newFakeServer(t, moveCap)
	old := dialIMAP
	dialIMAP = fs.dial
	t.Cleanup(func() { dialIMAP = old })
	return NewService(store), fs, acct
}

func seedLocal(t *testing.T, svc *Service, acct *Account, folder string, uid uint32, subject string) int64 {
	t.Helper()
	m := &Message{AccountID: acct.ID, Folder: folder, UID: uid, Subject: subject,
		From: "S <s@x.com>", Date: time.Now(), BodyText: "body"}
	if err := svc.Store.UpsertMessage(m); err != nil {
		t.Fatal(err)
	}
	local, err := svc.Store.FolderMessageUIDs(acct.ID, folder)
	if err != nil {
		t.Fatal(err)
	}
	return local[uid]
}

func TestFolderSpecialAndUTF7(t *testing.T) {
	if got := DecodeMailboxName("&V4NXPpCuTvY-"); got != "垃圾邮件" {
		t.Errorf("utf7 decode = %q", got)
	}
	if got := DecodeMailboxName("INBOX." + EncodeMailboxName("其他文件夹")); got != "INBOX.其他文件夹" {
		t.Errorf("utf7 decode2 = %q", got)
	}
	if enc := EncodeMailboxName("已发送"); DecodeMailboxName(enc) != "已发送" {
		t.Errorf("utf7 roundtrip %q", enc)
	}
	if got := DecodeMailboxName("a&-b"); got != "a&b" {
		t.Errorf("utf7 amp = %q", got)
	}
	cases := []struct{ name, flags, want string }{
		{"INBOX", "", FolderInbox},
		{"Sent Messages", `\HasNoChildren \Sent`, FolderSent},
		{"&V4NXPpCuTvY-", `\HasNoChildren`, FolderJunk},
		{"[Gmail]/Trash", `\Trash`, FolderTrash},
		{"INBOX.已删除", "", FolderTrash},
		{"垃圾邮件", "", FolderJunk},
		{"Archive", "", FolderArchive},
		{"[Gmail]/All Mail", `\All`, "all"},
		{"工作", "", ""},
	}
	for _, c := range cases {
		if got := DetectSpecialUse(c.name, c.flags, "/"); got != c.want {
			t.Errorf("DetectSpecialUse(%q,%q)=%q want %q", c.name, c.flags, got, c.want)
		}
	}
}

func TestAttachmentParse(t *testing.T) {
	raw := "From: S <s@x.com>\r\nSubject: att\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"BB\"\r\n\r\n" +
		"--BB\r\nContent-Type: multipart/alternative; boundary=\"AA\"\r\n\r\n" +
		"--AA\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nhello\r\n" +
		"--AA\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>hello</p>\r\n--AA--\r\n" +
		"--BB\r\nContent-Type: application/pdf; name=\"report.pdf\"\r\n" +
		"Content-Disposition: attachment; filename=\"report.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		"aGVsbG8gcGRm\r\n" +
		"--BB\r\nContent-Type: image/png\r\nContent-Disposition: inline; filename=\"=?UTF-8?B?5Zu+54mHLnBuZw==?=\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\naGk=\r\n--BB--\r\n"
	m, err := ParseMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !m.HasAttach || len(m.Attachments) != 2 {
		t.Fatalf("attachments: %+v", m.Attachments)
	}
	if m.Attachments[0].PartID != "2" || m.Attachments[0].Filename != "report.pdf" ||
		m.Attachments[0].Size != len("hello pdf") {
		t.Errorf("att0: %+v", m.Attachments[0])
	}
	if m.Attachments[1].PartID != "3" || m.Attachments[1].Filename != "图片.png" || !m.Attachments[1].Inline {
		t.Errorf("att1: %+v", m.Attachments[1])
	}
	data, err := ExtractAttachmentData([]byte(raw), "2")
	if err != nil || string(data) != "hello pdf" {
		t.Errorf("extract: %q %v", data, err)
	}
	if !strings.Contains(m.BodyText, "hello") {
		t.Errorf("body: %q", m.BodyText)
	}
}

func TestOrganizeOps(t *testing.T) {
	svc, fs, acct := setupOrganize(t, true)
	fs.addFolder("Sent", `\Sent`)
	fs.addFolder("Trash", `\Trash`)
	fs.addFolder("Archive", `\Archive`)
	fs.addFolder("工作", "")
	fs.addMsg("INBOX", 7, "one")
	fs.addMsg("INBOX", 8, "two")
	fs.addMsg("INBOX", 9, "three")
	// Folder list sync (as SyncAccount would).
	c, _ := svc.connect(acct)
	infos, err := c.ListFolderInfos()
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if _, err := svc.Store.UpsertFolders(acct.ID, infos); err != nil {
		t.Fatal(err)
	}
	id1 := seedLocal(t, svc, acct, "INBOX", 7, "one")
	id2 := seedLocal(t, svc, acct, "INBOX", 8, "two")
	id3 := seedLocal(t, svc, acct, "INBOX", 9, "three")

	// Star syncs \Flagged to server.
	if err := svc.MarkFlagged(id1, true); err != nil {
		t.Fatal(err)
	}
	if !fs.folders["INBOX"].msgs[7].flags[`\Flagged`] {
		t.Error("server not flagged")
	}
	if m, _ := svc.Store.GetMessage(id1); !m.Flagged {
		t.Error("local not flagged")
	}

	// Move via UID MOVE + COPYUID preserves local ID, updates folder/uid.
	if err := svc.MoveMessage(id1, "工作"); err != nil {
		t.Fatal(err)
	}
	m, err := svc.Store.GetMessage(id1)
	if err != nil || m.Folder != "工作" || m.UID != 100 {
		t.Errorf("after move: %+v %v", m, err)
	}
	if _, ok := fs.folders["INBOX"].msgs[7]; ok {
		t.Error("source still on server")
	}

	// Delete -> trash.
	if err := svc.DeleteMessage(id2); err != nil {
		t.Fatal(err)
	}
	if m, _ := svc.Store.GetMessage(id2); m.Folder != "Trash" {
		t.Errorf("delete folder=%q", m.Folder)
	}
	// Delete again in trash -> error pointing at purge.
	if err := svc.DeleteMessage(id2); err == nil || !strings.Contains(err.Error(), "彻底删除") {
		t.Errorf("delete in trash err=%v", err)
	}
	// Purge removes server-side and locally.
	if err := svc.PurgeMessage(id2); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.GetMessage(id2); err == nil {
		t.Error("purged row still local")
	}
	if len(fs.folders["Trash"].msgs) != 0 {
		t.Error("purged mail still on server")
	}

	// Archive by keyword.
	if err := svc.ArchiveMessage(id3); err != nil {
		t.Fatal(err)
	}
	if m, _ := svc.Store.GetMessage(id3); m.Folder != "Archive" {
		t.Errorf("archive folder=%q", m.Folder)
	}

	// Batch: star+read across folders, one bogus id.
	res := svc.BatchOrganize([]int64{id1, id3, 99999}, BatchStar, "")
	if res.OK != 2 || res.Failed != 1 {
		t.Errorf("batch star: %+v", res)
	}
	res = svc.BatchOrganize([]int64{id1, id3}, BatchDelete, "")
	if res.OK != 2 {
		t.Errorf("batch delete: %+v", res)
	}
	if len(fs.folders["Trash"].msgs) != 2 {
		t.Errorf("trash count=%d", len(fs.folders["Trash"].msgs))
	}
}

func TestMoveFallbackAndDeleteNoTrash(t *testing.T) {
	svc, fs, acct := setupOrganize(t, false) // no MOVE cap
	fs.addFolder("工作", "")
	fs.addMsg("INBOX", 7, "one")
	fs.addMsg("INBOX", 8, "two")
	c, _ := svc.connect(acct)
	infos, _ := c.ListFolderInfos()
	c.Close()
	svc.Store.UpsertFolders(acct.ID, infos)
	id1 := seedLocal(t, svc, acct, "INBOX", 7, "one")
	id2 := seedLocal(t, svc, acct, "INBOX", 8, "two")

	// COPY + \Deleted + UID EXPUNGE fallback.
	if err := svc.MoveMessage(id1, "工作"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.folders["INBOX"].msgs[7]; ok {
		t.Error("fallback move left source on server")
	}
	if len(fs.folders["工作"].msgs) != 1 {
		t.Error("fallback move dest empty")
	}

	// No trash folder: \Deleted + local hide, still on server.
	if err := svc.DeleteMessage(id2); err != nil {
		t.Fatal(err)
	}
	if !fs.folders["INBOX"].msgs[8].flags[`\Deleted`] {
		t.Error("server not marked deleted")
	}
	msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, InboxOnly: true})
	if len(msgs) != 0 {
		t.Errorf("deleted mail still listed: %d", len(msgs))
	}
	if m, _ := svc.Store.GetMessage(id2); !m.Deleted {
		t.Error("local deleted flag not set")
	}
}

func TestSyncFoldersAndAttachmentDownload(t *testing.T) {
	svc, fs, acct := setupOrganize(t, true)
	fs.addFolder("Sent", `\Sent`)
	fs.addFolder("工作", "")
	m1 := fs.addMsg("INBOX", 7, "inbox mail")
	m1.parts = map[string]string{"2": "aGVsbG8gcGRm\r\n"}
	m1.raw = "From: S <s@x.com>\r\nSubject: inbox mail\r\nDate: Mon, 15 Dec 2026 10:00:00 +0800\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"BB\"\r\n\r\n" +
		"--BB\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nhello\r\n" +
		"--BB\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"r.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\naGVsbG8gcGRm\r\n--BB--\r\n"
	fs.addMsg("Sent", 5, "sent mail")
	fs.addMsg("工作", 3, "work mail")

	if err := svc.SyncAccount(acct.ID); err != nil {
		t.Fatal(err)
	}
	// INBOX + Sent auto-synced; user folder not yet.
	if msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, Folder: "Sent"}); len(msgs) != 1 {
		t.Errorf("sent synced=%d", len(msgs))
	}
	if msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, Folder: "工作"}); len(msgs) != 0 {
		t.Errorf("user folder should sync on demand, got %d", len(msgs))
	}
	if err := svc.SyncFolder(acct.ID, "工作"); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, Folder: "工作"}); len(msgs) != 1 {
		t.Errorf("work synced=%d", len(msgs))
	}
	// Aggregate inbox excludes Sent/工作.
	if msgs, _ := svc.Store.ListMessages(ListOptions{InboxOnly: true}); len(msgs) != 1 {
		t.Errorf("aggregate inbox=%d", len(msgs))
	}
	folders, _ := svc.Store.ListFolders(acct.ID)
	if len(folders) != 3 {
		t.Errorf("folders=%d", len(folders))
	}

	// Attachment metadata from sync + on-demand download + cache.
	inbox, _ := svc.Store.ListMessages(ListOptions{AccountID: acct.ID, Folder: "INBOX"})
	atts, err := svc.EnsureAttachments(inbox[0].ID)
	if err != nil || len(atts) != 1 || atts[0].Filename != "r.pdf" {
		t.Fatalf("atts=%+v err=%v", atts, err)
	}
	name, _, data, err := svc.DownloadAttachment(inbox[0].ID, atts[0].ID)
	if err != nil || name != "r.pdf" || string(data) != "hello pdf" {
		t.Errorf("download %q %q %v", name, data, err)
	}
	if fs.partFetch != 1 {
		t.Errorf("partFetch=%d", fs.partFetch)
	}
	if _, _, data, err = svc.DownloadAttachment(inbox[0].ID, atts[0].ID); err != nil || string(data) != "hello pdf" {
		t.Errorf("cached download %q %v", data, err)
	}
	if fs.partFetch != 1 {
		t.Errorf("cache miss, partFetch=%d", fs.partFetch)
	}
}

func TestMigrateV4ToV5(t *testing.T) {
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
		Email: "me@qq.com", Provider: "qq", IMAPHost: "imap.qq.com", AuthCode: "x"})
	if err != nil {
		t.Fatal(err)
	}
	seedLocal(t, NewService(store), acct, "INBOX", 7, "旧邮件")
	store.db.Exec(`UPDATE accounts SET last_uid=42, uid_validity=9 WHERE id=?`, acct.ID)
	// Roll back to a v0.4-shaped schema.
	store.db.Exec(`DROP TABLE folders`)
	store.db.Exec(`DROP TABLE attachments`)
	store.db.Exec(`ALTER TABLE messages DROP COLUMN deleted`)
	store.SetSetting("schema_version", "4")
	store.Close()

	store2, err := OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if v := store2.GetSettingDefault("schema_version", ""); v != "7" {
		t.Errorf("schema=%q", v)
	}
	f, err := store2.GetFolder(acct.ID, "INBOX")
	if err != nil || f.LastUID != 42 || f.UIDValidity != 9 || f.SpecialUse != FolderInbox {
		t.Errorf("seeded inbox folder: %+v %v", f, err)
	}
	if msgs, _ := store2.ListMessages(ListOptions{InboxOnly: true}); len(msgs) != 1 {
		t.Errorf("messages after migrate=%d", len(msgs))
	}
	if a, _ := store2.GetAccount(acct.ID); a.LastUID != 42 {
		t.Errorf("account cursor=%d", a.LastUID)
	}
}
