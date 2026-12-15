package core

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"path/filepath"
	"strings"
	"time"
)

// SMTPConfig is the per-account outgoing server configuration.
type SMTPConfig struct {
	Host     string
	Port     int
	Security string // ssl | starttls | none
	Username string
	Password string // auth code; never logged
}

// loginAuth implements AUTH LOGIN (QQ/163 prefer it over PLAIN).
type loginAuth struct{ username, password string }

func (a loginAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", nil, nil
}

func (a loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(string(fromServer)) {
	case "username:":
		return []byte(a.username), nil
	case "password:":
		return []byte(a.password), nil
	}
	return nil, fmt.Errorf("unexpected AUTH LOGIN challenge")
}

// sendSMTP delivers raw MIME to recipients. It is a variable so tests
// can substitute a fake server endpoint via config instead.
func sendSMTP(cfg SMTPConfig, from string, rcpts []string, raw []byte) error {
	addr := net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port))
	d := &net.Dialer{Timeout: 20 * time.Second}
	var conn net.Conn
	var err error
	tlsCfg := &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}
	if cfg.Security == "ssl" {
		conn, err = tls.DialWithDialer(d, "tcp", addr, tlsCfg)
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("连接 SMTP 服务器 %s 失败: %w", addr, err)
	}
	conn.SetDeadline(time.Now().Add(60 * time.Second))
	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("SMTP 握手失败: %w", err)
	}
	defer c.Close()
	if cfg.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("SMTP 服务器不支持 STARTTLS")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("SMTP STARTTLS 失败: %w", err)
		}
	}
	if ok, mechs := c.Extension("AUTH"); ok {
		var auth smtp.Auth
		if strings.Contains(strings.ToUpper(mechs), "LOGIN") {
			auth = loginAuth{cfg.Username, cfg.Password}
		} else {
			auth = smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		}
		if err := c.Auth(auth); err != nil {
			// Do not include credentials; server text only.
			return fmt.Errorf("SMTP 认证失败（检查授权码）: %w", err)
		}
	}
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM 被拒: %w", err)
	}
	for _, rcpt := range rcpts {
		if err := c.Rcpt(rcpt); err != nil {
			return fmt.Errorf("收件人 %s 被服务器拒绝: %w", rcpt, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA 失败: %w", err)
	}
	if _, err := w.Write(raw); err != nil {
		return fmt.Errorf("发送邮件内容失败: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("服务器未接受邮件: %w", err)
	}
	return c.Quit()
}

func newMessageID(from string) string {
	b := make([]byte, 12)
	rand.Read(b)
	domain := emailDomain(from)
	if domain == "" {
		domain = "youshu.local"
	}
	return fmt.Sprintf("<%s.%d@%s>", hex.EncodeToString(b), time.Now().Unix(), domain)
}

func encodeHeader(s string) string {
	return mime.BEncoding.Encode("UTF-8", s)
}

func formatAddress(name, addr string) string {
	if strings.TrimSpace(name) == "" {
		return addr
	}
	a := mail.Address{Name: name, Address: addr}
	return a.String()
}

// BuildMIME renders an Outgoing into RFC 5322 bytes. Body is plain text
// (no HTML part: nothing user/AI supplied is interpreted as markup).
// Bcc recipients are envelope-only and never appear in headers.
func BuildMIME(fromName, from string, o *Outgoing, messageID string, date time.Time) []byte {
	var buf bytes.Buffer
	hdr := func(k, v string) { fmt.Fprintf(&buf, "%s: %s\r\n", k, v) }
	hdr("From", formatAddress(fromName, from))
	hdr("To", strings.Join(o.To, ", "))
	if len(o.Cc) > 0 {
		hdr("Cc", strings.Join(o.Cc, ", "))
	}
	hdr("Subject", encodeHeader(o.Subject))
	hdr("Date", date.Format(time.RFC1123Z))
	hdr("Message-ID", messageID)
	if o.InReplyTo != "" {
		hdr("In-Reply-To", o.InReplyTo)
	}
	if o.References != "" {
		hdr("References", o.References)
	}
	hdr("MIME-Version", "1.0")
	hdr("X-Mailer", "YouShu")

	body := strings.ReplaceAll(o.Body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\n", "\r\n")
	if !strings.HasSuffix(body, "\r\n") {
		body += "\r\n"
	}

	if len(o.Attachments) == 0 {
		hdr("Content-Type", `text/plain; charset="UTF-8"`)
		hdr("Content-Transfer-Encoding", "base64")
		buf.WriteString("\r\n")
		writeBase64(&buf, []byte(body))
		return buf.Bytes()
	}

	mw := multipart.NewWriter(&buf)
	hdr("Content-Type", fmt.Sprintf(`multipart/mixed; boundary="%s"`, mw.Boundary()))
	buf.WriteString("\r\n")

	textHdr := textproto.MIMEHeader{}
	textHdr.Set("Content-Type", `text/plain; charset="UTF-8"`)
	textHdr.Set("Content-Transfer-Encoding", "base64")
	if pw, err := mw.CreatePart(textHdr); err == nil {
		var b bytes.Buffer
		writeBase64(&b, []byte(body))
		pw.Write(b.Bytes())
	}
	for _, at := range o.Attachments {
		ct := at.ContentType
		if ct == "" {
			ct = mime.TypeByExtension(filepath.Ext(at.Filename))
		}
		if ct == "" {
			ct = "application/octet-stream"
		}
		ah := textproto.MIMEHeader{}
		ah.Set("Content-Type", ct)
		ah.Set("Content-Transfer-Encoding", "base64")
		// RFC 2231 filename* for non-ASCII names, plus ASCII fallback.
		ah.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`,
			asciiFilename(at.Filename), rfc2231Encode(at.Filename)))
		if pw, err := mw.CreatePart(ah); err == nil {
			var b bytes.Buffer
			writeBase64(&b, at.Data)
			pw.Write(b.Bytes())
		}
	}
	mw.Close()
	return buf.Bytes()
}

func writeBase64(buf *bytes.Buffer, data []byte) {
	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		buf.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	buf.WriteString(enc + "\r\n")
}

func asciiFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r >= 0x20 && r < 0x7f && r != '"' && r != '\\' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "attachment"
	}
	return b.String()
}

func rfc2231Encode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.ContainsRune("!#$&+-.^_`|~", rune(c)) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
