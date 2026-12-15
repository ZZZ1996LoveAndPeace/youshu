package core

import (
	"fmt"
	"log"
	"strings"
	"time"
)

// applyAccountDefaults fills default BCC and appends the account
// signature when the body does not already end with it. Used for
// MCP-created drafts and direct sends; the UI pre-fills both visibly,
// so UI sends pass through unchanged.
func applyAccountDefaults(acct *Account, o *Outgoing) {
	if len(o.Bcc) == 0 && strings.TrimSpace(acct.DefaultBCC) != "" {
		if bcc, err := ParseAddressList(acct.DefaultBCC); err == nil {
			o.Bcc = bcc
		}
	}
	sig := strings.TrimSpace(acct.Signature)
	if sig != "" && !strings.Contains(o.Body, sig) {
		body := strings.TrimRight(o.Body, " \t\r\n")
		if body != "" {
			body += "\n\n"
		}
		o.Body = body + sig + "\n"
	}
}

// CreateDraft stores a draft. AI drafts get account signature/default
// BCC applied at creation so what gavin reviews is exactly what sends.
func (s *Service) CreateDraft(o *Outgoing, source string) (*Draft, error) {
	acct, err := s.Store.GetAccount(o.AccountID)
	if err != nil {
		return nil, fmt.Errorf("发件账号不存在")
	}
	if source == DraftSourceAI {
		applyAccountDefaults(acct, o)
	}
	if len(o.To) > 0 {
		if err := o.Validate(); err != nil {
			return nil, err
		}
	}
	return s.Store.SaveDraft(&Draft{
		AccountID: o.AccountID, Source: source,
		To: o.To, Cc: o.Cc, Bcc: o.Bcc, Subject: o.Subject, Body: o.Body,
		InReplyTo: o.InReplyTo, References: o.References, Attachments: o.Attachments,
	})
}

// SendMail sends immediately and records the audit entry. source is one
// of the SentSource* constants.
func (s *Service) SendMail(o *Outgoing, source string) (*SentMail, error) {
	acct, err := s.Store.GetAccount(o.AccountID)
	if err != nil {
		return nil, fmt.Errorf("发件账号不存在")
	}
	if source == SentSourceAIDirect {
		applyAccountDefaults(acct, o)
	}
	return s.send(acct, o, source)
}

// SendDraft sends a stored draft and deletes it on success. viaUI marks
// the human-approval path for AI drafts.
func (s *Service) SendDraft(draftID int64, viaUI bool) (*SentMail, error) {
	d, err := s.Store.GetDraft(draftID)
	if err != nil {
		return nil, fmt.Errorf("草稿不存在")
	}
	acct, err := s.Store.GetAccount(d.AccountID)
	if err != nil {
		return nil, fmt.Errorf("发件账号不存在")
	}
	source := SentSourceUI
	switch {
	case d.Source == DraftSourceAI && viaUI:
		source = SentSourceAIDraftOK
	case d.Source == DraftSourceAI:
		source = SentSourceAIDraftMCP
	case !viaUI:
		source = SentSourceUIDraftMCP
	}
	sent, err := s.send(acct, d.Outgoing(), source)
	if err != nil {
		return nil, err // draft kept for retry
	}
	s.Store.DeleteDraft(draftID)
	return sent, nil
}

func (s *Service) send(acct *Account, o *Outgoing, source string) (*SentMail, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if acct.SMTPHost == "" {
		return nil, fmt.Errorf("账号 %s 未配置 SMTP 服务器（设置中心 → 邮箱与签名 → 编辑）", acct.Email)
	}
	code, err := s.Store.AccountAuthCode(acct.ID)
	if err != nil {
		return nil, err
	}
	messageID := newMessageID(acct.Email)
	raw := BuildMIME(acct.DisplayName, acct.Email, o, messageID, time.Now())
	cfg := SMTPConfig{
		Host: acct.SMTPHost, Port: acct.SMTPPort, Security: acct.SMTPSecurity,
		Username: acct.Email, Password: code,
	}
	if err := sendSMTP(cfg, acct.Email, o.Recipients(), raw); err != nil {
		log.Printf("send from %s source=%s failed: %v", acct.Email, source, err)
		return nil, err
	}
	sent, err := s.Store.SaveSent(&SentMail{
		AccountID: acct.ID, Source: source,
		To: o.To, Cc: o.Cc, Bcc: o.Bcc, Subject: o.Subject, Body: o.Body,
		MessageID: messageID, Attachments: o.Attachments, AppendStatus: "pending",
	})
	if err != nil {
		// Mail already delivered; audit persistence failure must not
		// report the send as failed.
		log.Printf("send audit save failed: %v", err)
		return &SentMail{AccountID: acct.ID, Source: source, To: o.To, Subject: o.Subject,
			MessageID: messageID, AppendStatus: "audit-save-failed", SentAt: time.Now()}, nil
	}
	// Best-effort APPEND to the server Sent folder; never blocks success.
	status := s.appendToSent(acct, raw)
	s.Store.UpdateSentAppendStatus(sent.ID, status)
	sent.AppendStatus = status
	log.Printf("sent from %s to %v source=%s append=%s", acct.Email, o.To, source, status)
	return sent, nil
}

var sentFolderCandidates = []string{"Sent", "Sent Messages", "已发送", "已发送邮件", "INBOX.Sent"}

func (s *Service) appendToSent(acct *Account, raw []byte) string {
	if acct.IsPOP3() {
		// Sending still goes through SMTP; POP3 has no server Sent
		// folder to APPEND to, so the audit record is local only.
		return "local-only: POP3 账号无服务器 Sent 文件夹，仅本地留痕"
	}
	c, err := s.connect(acct)
	if err != nil {
		return "failed: " + err.Error()
	}
	defer c.Close()
	folder := ""
	if folders, err := c.ListFolders(); err == nil {
		for name, flags := range folders {
			if strings.Contains(flags, `\Sent`) {
				folder = name
				break
			}
		}
		if folder == "" {
			for _, cand := range sentFolderCandidates {
				if _, ok := folders[cand]; ok {
					folder = cand
					break
				}
			}
		}
	}
	if folder == "" {
		folder = "Sent"
	}
	if err := c.Append(folder, raw); err != nil {
		return "failed: " + err.Error()
	}
	return "ok: " + folder
}

// ReplyDraft builds the prefilled compose content for reply/reply-all/
// forward of a stored message.
func ReplyContent(m *Message, mode string, selfEmail string) (to, cc []string, subject, body, inReplyTo, references string) {
	subj := m.Subject
	switch mode {
	case "forward":
		if !strings.HasPrefix(strings.ToLower(subj), "fwd:") {
			subj = "Fwd: " + subj
		}
		body = fmt.Sprintf("\n\n---------- 转发邮件 ----------\n发件人: %s\n日期: %s\n主题: %s\n收件人: %s\n\n%s",
			m.From, m.Date.Format("2006-01-02 15:04"), m.Subject, m.To, m.BodyText)
		return nil, nil, subj, body, "", ""
	default: // reply / replyall
		if !strings.HasPrefix(strings.ToLower(subj), "re:") {
			subj = "Re: " + subj
		}
		if m.FromEmail != "" {
			to = []string{m.FromEmail}
		}
		if mode == "replyall" {
			if orig, err := ParseAddressList(m.To); err == nil {
				for _, a := range orig {
					if !strings.EqualFold(a, selfEmail) && !strings.EqualFold(a, m.FromEmail) {
						cc = append(cc, a)
					}
				}
			}
		}
		quoted := strings.ReplaceAll(strings.TrimRight(m.BodyText, "\n"), "\n", "\n> ")
		body = fmt.Sprintf("\n\n在 %s，%s 写道：\n> %s",
			m.Date.Format("2006-01-02 15:04"), m.From, quoted)
		return to, cc, subj, body, m.MessageID, m.MessageID
	}
}
