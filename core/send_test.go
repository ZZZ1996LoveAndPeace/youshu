package core

import (
	"bufio"
	"encoding/base64"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeSMTP is a minimal SMTP server speaking AUTH LOGIN, capturing the
// envelope and DATA payload.
type fakeSMTP struct {
	ln     net.Listener
	rcpts  []string
	data   string
	authOK bool
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{ln: ln}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		reply := func(s string) { conn.Write([]byte(s + "\r\n")) }
		reply("220 fake ESMTP")
		inData := false
		var data strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if strings.TrimRight(line, "\r\n") == "." {
					inData = false
					f.data = data.String()
					reply("250 OK queued")
					continue
				}
				data.WriteString(line)
				continue
			}
			upper := strings.ToUpper(line)
			switch {
			case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
				reply("250-fake")
				reply("250 AUTH LOGIN")
			case strings.HasPrefix(upper, "AUTH LOGIN"):
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				user, _ := r.ReadString('\n')
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				pass, _ := r.ReadString('\n')
				u, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(user))
				p, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(pass))
				f.authOK = string(u) == "me@qq.com" && string(p) == "authcode123"
				reply("235 Authentication successful")
			case strings.HasPrefix(upper, "MAIL FROM"):
				reply("250 OK")
			case strings.HasPrefix(upper, "RCPT TO"):
				f.rcpts = append(f.rcpts, strings.TrimSpace(line))
				reply("250 OK")
			case strings.HasPrefix(upper, "DATA"):
				inData = true
				reply("354 End data with <CR><LF>.<CR><LF>")
			case strings.HasPrefix(upper, "QUIT"):
				reply("221 Bye")
				return
			default:
				reply("250 OK")
			}
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeSMTP) port() int {
	_, p, _ := net.SplitHostPort(f.ln.Addr().String())
	n, _ := strconv.Atoi(p)
	return n
}

func testService(t *testing.T, smtpPort int) (*Service, *Account) {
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
		Email: "me@qq.com", DisplayName: "张三", Provider: "qq",
		IMAPHost: "127.0.0.1", IMAPPort: 1, // APPEND will fail fast; must not block send
		SMTPHost: "127.0.0.1", SMTPPort: smtpPort, SMTPSecurity: "none",
		Signature: "此致\n张三", DefaultBCC: "archive@example.com",
		AuthCode: "authcode123",
	})
	if err != nil {
		t.Fatal(err)
	}
	return NewService(store), acct
}

func TestSendMailViaFakeSMTP(t *testing.T) {
	fake := startFakeSMTP(t)
	svc, acct := testService(t, fake.port())

	sent, err := svc.SendMail(&Outgoing{
		AccountID: acct.ID,
		To:        []string{"you@example.com"},
		Subject:   "中文主题测试",
		Body:      "你好，这是正文。",
		Attachments: []Attachment{
			{Filename: "报告.txt", ContentType: "text/plain", Data: []byte("附件内容")},
		},
	}, SentSourceAIDirect)
	if err != nil {
		t.Fatal(err)
	}
	if !fake.authOK {
		t.Error("AUTH LOGIN credentials not received correctly")
	}
	// Default BCC applied for AI direct send: envelope has 2 rcpts,
	// but Bcc must not appear in headers.
	if len(fake.rcpts) != 2 {
		t.Errorf("rcpts = %v, want to+bcc", fake.rcpts)
	}
	if strings.Contains(fake.data, "Bcc:") || strings.Contains(fake.data, "archive@example.com") {
		t.Error("BCC leaked into message headers")
	}
	if !strings.Contains(fake.data, "=?UTF-8?b?") {
		t.Error("subject not RFC2047 encoded")
	}
	if !strings.Contains(fake.data, "multipart/mixed") {
		t.Error("attachment multipart missing")
	}
	if !strings.Contains(fake.data, "filename*=UTF-8''") {
		t.Error("RFC2231 filename missing")
	}
	// Signature appended, audit record stored, APPEND failure recorded
	// but did not block the send.
	if !strings.Contains(sent.Body, "此致") {
		t.Error("signature not appended")
	}
	if sent.Source != SentSourceAIDirect {
		t.Errorf("source = %s", sent.Source)
	}
	if !strings.HasPrefix(sent.AppendStatus, "failed") {
		t.Errorf("append_status = %q, want failed (no IMAP in test)", sent.AppendStatus)
	}
	list, err := svc.Store.ListSent(10, false)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListSent = %v, %v", list, err)
	}
	if len(list[0].Attachments) != 1 || list[0].Attachments[0].Filename != "报告.txt" {
		t.Errorf("sent attachments = %+v", list[0].Attachments)
	}
}

func TestDraftApprovalFlow(t *testing.T) {
	fake := startFakeSMTP(t)
	svc, acct := testService(t, fake.port())

	d, err := svc.CreateDraft(&Outgoing{
		AccountID: acct.ID, To: []string{"you@example.com"},
		Subject: "AI 草稿", Body: "请审批。",
	}, DraftSourceAI)
	if err != nil {
		t.Fatal(err)
	}
	if d.Source != DraftSourceAI || len(d.Bcc) != 1 {
		t.Errorf("draft = %+v", d)
	}
	if !strings.Contains(d.Body, "此致") {
		t.Error("signature not applied at draft creation")
	}
	drafts, _ := svc.Store.ListDrafts(10)
	if len(drafts) != 1 {
		t.Fatalf("drafts = %d", len(drafts))
	}
	sent, err := svc.SendDraft(d.ID, true) // human approval in UI
	if err != nil {
		t.Fatal(err)
	}
	if sent.Source != SentSourceAIDraftOK {
		t.Errorf("source = %s, want ai_draft_ok", sent.Source)
	}
	if drafts, _ := svc.Store.ListDrafts(10); len(drafts) != 0 {
		t.Error("draft not deleted after send")
	}
}

func TestDraftCRUDAndValidation(t *testing.T) {
	svc, acct := testService(t, 1)
	d, err := svc.Store.SaveDraft(&Draft{
		AccountID: acct.ID, Source: DraftSourceUI,
		To: []string{"a@example.com"}, Subject: "s", Body: "b",
		Attachments: []Attachment{{Filename: "x.bin", Data: []byte{1, 2, 3}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Store.GetDraft(d.ID)
	if err != nil || len(got.Attachments) != 1 || len(got.Attachments[0].Data) != 3 {
		t.Fatalf("GetDraft = %+v, %v", got, err)
	}
	got.Subject = "s2"
	if _, err := svc.Store.SaveDraft(got); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.DeleteDraft(d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.GetDraft(d.ID); err == nil {
		t.Error("deleted draft still readable")
	}
	// Validation
	if err := (&Outgoing{}).Validate(); err == nil {
		t.Error("empty recipients accepted")
	}
	if err := (&Outgoing{To: []string{"not-an-address"}}).Validate(); err == nil {
		t.Error("bad recipient accepted")
	}
	big := &Outgoing{To: []string{"a@example.com"},
		Attachments: []Attachment{{Filename: "big", Data: make([]byte, MaxAttachmentBytes+1)}}}
	if err := big.Validate(); err == nil {
		t.Error("oversize attachment accepted")
	}
	if _, err := ParseAddressList("张三 <a@example.com>；b@example.com"); err != nil {
		t.Errorf("ParseAddressList: %v", err)
	}
}

func TestBuildMIMEPlain(t *testing.T) {
	raw := BuildMIME("张三", "me@qq.com", &Outgoing{
		To: []string{"you@example.com"}, Subject: "hi", Body: "line1\nline2",
		InReplyTo: "<abc@example.com>", References: "<abc@example.com>",
	}, "<id@me>", time.Now())
	s := string(raw)
	for _, want := range []string{"In-Reply-To: <abc@example.com>", "Message-ID: <id@me>",
		`text/plain; charset="UTF-8"`, "X-Mailer: YouShu"} {
		if !strings.Contains(s, want) {
			t.Errorf("MIME missing %q", want)
		}
	}
	// Body base64 round-trips.
	parts := strings.Split(s, "\r\n\r\n")
	dec, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(parts[1], "\r\n", ""))
	if err != nil || !strings.Contains(string(dec), "line1\r\nline2") {
		t.Errorf("body decode = %q, %v", dec, err)
	}
}

func TestReplyContent(t *testing.T) {
	m := &Message{Subject: "问题", From: "李四 <li@example.com>", FromEmail: "li@example.com",
		To: "me@qq.com, wang@example.com", BodyText: "原文", MessageID: "<m1@example.com>",
		Date: time.Now()}
	to, cc, subj, body, irt, _ := ReplyContent(m, "replyall", "me@qq.com")
	if len(to) != 1 || to[0] != "li@example.com" || len(cc) != 1 || cc[0] != "wang@example.com" {
		t.Errorf("to/cc = %v/%v", to, cc)
	}
	if subj != "Re: 问题" || irt != "<m1@example.com>" || !strings.Contains(body, "> 原文") {
		t.Errorf("subj/body/irt = %q %q %q", subj, body, irt)
	}
	_, _, subj, _, _, _ = ReplyContent(m, "forward", "me@qq.com")
	if subj != "Fwd: 问题" {
		t.Errorf("forward subj = %q", subj)
	}
}
