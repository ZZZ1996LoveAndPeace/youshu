package core

import (
	"database/sql"
	"fmt"
	"net/mail"
	"strings"
	"time"
)

// Attachment size limits for outgoing mail. Most CN providers cap a
// message around 25–50MB; we stay conservative so sends fail fast
// locally instead of after a long upload.
const (
	MaxAttachmentBytes = 10 << 20 // single file
	MaxOutgoingBytes   = 20 << 20 // all attachments together
)

type Attachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Size        int    `json:"size"`
	Data        []byte `json:"-"`
}

// Outgoing is one message to send (or the content of a draft).
type Outgoing struct {
	AccountID   int64        `json:"account_id"`
	To          []string     `json:"to"`
	Cc          []string     `json:"cc,omitempty"`
	Bcc         []string     `json:"bcc,omitempty"`
	Subject     string       `json:"subject"`
	Body        string       `json:"body"`
	InReplyTo   string       `json:"in_reply_to,omitempty"`
	References  string       `json:"references,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Recipients returns the SMTP envelope recipient list (To+Cc+Bcc, deduped).
func (o *Outgoing) Recipients() []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{o.To, o.Cc, o.Bcc} {
		for _, a := range list {
			k := strings.ToLower(a)
			if !seen[k] {
				seen[k] = true
				out = append(out, a)
			}
		}
	}
	return out
}

// ParseAddressList parses a comma/semicolon separated recipient list.
// Entries may be bare addresses or "Name <addr>"; only addresses are kept.
func ParseAddressList(s string) ([]string, error) {
	s = strings.NewReplacer("；", ",", "，", ",", ";", ",").Replace(s)
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		addr, err := mail.ParseAddress(part)
		if err != nil {
			return nil, fmt.Errorf("收件人地址无效: %s", part)
		}
		out = append(out, addr.Address)
	}
	return out, nil
}

// Validate checks recipients, subject/body presence is not required
// (empty subject is allowed), and attachment size limits.
func (o *Outgoing) Validate() error {
	if len(o.To) == 0 {
		return fmt.Errorf("请填写收件人")
	}
	for _, list := range [][]string{o.To, o.Cc, o.Bcc} {
		for _, a := range list {
			if _, err := mail.ParseAddress(a); err != nil || !strings.Contains(a, "@") {
				return fmt.Errorf("收件人地址无效: %s", a)
			}
			if strings.ContainsAny(a, "\r\n") {
				return fmt.Errorf("收件人地址无效: %s", a)
			}
		}
	}
	if strings.ContainsAny(o.Subject, "\r\n") {
		return fmt.Errorf("主题不能包含换行")
	}
	total := 0
	for _, at := range o.Attachments {
		if len(at.Data) > MaxAttachmentBytes {
			return fmt.Errorf("附件 %s 超过单文件上限 %dMB", at.Filename, MaxAttachmentBytes>>20)
		}
		total += len(at.Data)
	}
	if total > MaxOutgoingBytes {
		return fmt.Errorf("附件总大小超过上限 %dMB", MaxOutgoingBytes>>20)
	}
	return nil
}

// Draft sources.
const (
	DraftSourceUI = "ui"
	DraftSourceAI = "ai"
)

// Draft is a locally stored draft; UI and MCP share the same table so an
// AI-created draft shows up in the UI for approval.
type Draft struct {
	ID          int64        `json:"id"`
	AccountID   int64        `json:"account_id"`
	AccountMail string       `json:"account_email,omitempty"`
	Source      string       `json:"source"` // ui | ai
	To          []string     `json:"to"`
	Cc          []string     `json:"cc,omitempty"`
	Bcc         []string     `json:"bcc,omitempty"`
	Subject     string       `json:"subject"`
	Body        string       `json:"body"`
	InReplyTo   string       `json:"in_reply_to,omitempty"`
	References  string       `json:"references,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"` // metadata; Data loaded on demand
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
}

func (d *Draft) Outgoing() *Outgoing {
	return &Outgoing{
		AccountID: d.AccountID, To: d.To, Cc: d.Cc, Bcc: d.Bcc,
		Subject: d.Subject, Body: d.Body,
		InReplyTo: d.InReplyTo, References: d.References,
		Attachments: d.Attachments,
	}
}

// Sent sources (send audit trail).
const (
	SentSourceUI         = "ui"           // sent from the web UI
	SentSourceAIDirect   = "ai_direct"    // MCP send_mail (mail:send)
	SentSourceAIDraftOK  = "ai_draft_ok"  // AI draft approved & sent in UI
	SentSourceAIDraftMCP = "ai_draft_mcp" // AI draft sent via MCP send_draft
	SentSourceUIDraftMCP = "ui_draft_mcp" // UI draft sent via MCP send_draft
)

// SentMail is the local sent record + audit entry.
type SentMail struct {
	ID           int64        `json:"id"`
	AccountID    int64        `json:"account_id"`
	AccountMail  string       `json:"account_email,omitempty"`
	Source       string       `json:"source"`
	To           []string     `json:"to"`
	Cc           []string     `json:"cc,omitempty"`
	Bcc          []string     `json:"bcc,omitempty"`
	Subject      string       `json:"subject"`
	Body         string       `json:"body,omitempty"`
	MessageID    string       `json:"message_id,omitempty"`
	Attachments  []Attachment `json:"attachments,omitempty"` // metadata only
	AppendStatus string       `json:"append_status"`         // ok | failed: ... | skipped
	SentAt       time.Time    `json:"sent_at"`
}

// --- store: drafts ---

func joinAddrs(list []string) string { return strings.Join(list, ", ") }

func splitAddrs(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// SaveDraft inserts (ID=0) or updates a draft, replacing its attachments
// when Attachments is non-nil.
func (s *Store) SaveDraft(d *Draft) (*Draft, error) {
	now := time.Now().Unix()
	if d.Source == "" {
		d.Source = DraftSourceUI
	}
	var id int64
	if d.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO drafts(account_id,source,to_addr,cc_addr,bcc_addr,subject,body,in_reply_to,references_hdr,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			d.AccountID, d.Source, joinAddrs(d.To), joinAddrs(d.Cc), joinAddrs(d.Bcc),
			d.Subject, d.Body, d.InReplyTo, d.References, now, now)
		if err != nil {
			return nil, err
		}
		id, _ = res.LastInsertId()
	} else {
		_, err := s.db.Exec(`UPDATE drafts SET account_id=?,to_addr=?,cc_addr=?,bcc_addr=?,subject=?,body=?,in_reply_to=?,references_hdr=?,updated_at=? WHERE id=?`,
			d.AccountID, joinAddrs(d.To), joinAddrs(d.Cc), joinAddrs(d.Bcc),
			d.Subject, d.Body, d.InReplyTo, d.References, now, d.ID)
		if err != nil {
			return nil, err
		}
		id = d.ID
	}
	if d.Attachments != nil {
		if _, err := s.db.Exec(`DELETE FROM draft_attachments WHERE draft_id=?`, id); err != nil {
			return nil, err
		}
		for _, at := range d.Attachments {
			if _, err := s.db.Exec(`INSERT INTO draft_attachments(draft_id,filename,content_type,data) VALUES(?,?,?,?)`,
				id, at.Filename, at.ContentType, at.Data); err != nil {
				return nil, err
			}
		}
	}
	return s.GetDraft(id)
}

const draftCols = `d.id,d.account_id,a.email,d.source,d.to_addr,d.cc_addr,d.bcc_addr,d.subject,d.body,d.in_reply_to,d.references_hdr,d.created_at,d.updated_at`

func scanDraft(row interface{ Scan(...any) error }) (*Draft, error) {
	var d Draft
	var to, cc, bcc string
	var created, updated int64
	err := row.Scan(&d.ID, &d.AccountID, &d.AccountMail, &d.Source, &to, &cc, &bcc,
		&d.Subject, &d.Body, &d.InReplyTo, &d.References, &created, &updated)
	if err != nil {
		return nil, err
	}
	d.To, d.Cc, d.Bcc = splitAddrs(to), splitAddrs(cc), splitAddrs(bcc)
	d.CreatedAt = time.Unix(created, 0)
	d.UpdatedAt = time.Unix(updated, 0)
	return &d, nil
}

func (s *Store) draftAttachments(draftID int64, withData bool) ([]Attachment, error) {
	cols := "filename,content_type,length(data)"
	if withData {
		cols = "filename,content_type,data"
	}
	rows, err := s.db.Query(`SELECT `+cols+` FROM draft_attachments WHERE draft_id=? ORDER BY id`, draftID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Attachment
	for rows.Next() {
		var at Attachment
		if withData {
			if err := rows.Scan(&at.Filename, &at.ContentType, &at.Data); err != nil {
				return nil, err
			}
			at.Size = len(at.Data)
		} else {
			if err := rows.Scan(&at.Filename, &at.ContentType, &at.Size); err != nil {
				return nil, err
			}
		}
		out = append(out, at)
	}
	return out, rows.Err()
}

// GetDraft loads a draft including attachment data (ready to send/edit).
func (s *Store) GetDraft(id int64) (*Draft, error) {
	d, err := scanDraft(s.db.QueryRow(
		`SELECT `+draftCols+` FROM drafts d JOIN accounts a ON a.id=d.account_id WHERE d.id=?`, id))
	if err != nil {
		return nil, err
	}
	d.Attachments, err = s.draftAttachments(id, true)
	return d, err
}

// ListDrafts returns drafts newest-updated first, attachment metadata only.
func (s *Store) ListDrafts(limit int) ([]*Draft, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT `+draftCols+` FROM drafts d JOIN accounts a ON a.id=d.account_id
		ORDER BY d.updated_at DESC, d.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Draft
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, d := range out {
		d.Attachments, _ = s.draftAttachments(d.ID, false)
	}
	return out, nil
}

func (s *Store) DeleteDraft(id int64) error {
	_, err := s.db.Exec(`DELETE FROM drafts WHERE id=?`, id)
	return err
}

func (s *Store) DraftCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM drafts`).Scan(&n)
	return n, err
}

// --- store: sent ---

func (s *Store) SaveSent(m *SentMail) (*SentMail, error) {
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO sent_mails(account_id,source,to_addr,cc_addr,bcc_addr,subject,body,message_id,append_status,sent_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		m.AccountID, m.Source, joinAddrs(m.To), joinAddrs(m.Cc), joinAddrs(m.Bcc),
		m.Subject, m.Body, m.MessageID, m.AppendStatus, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	for _, at := range m.Attachments {
		s.db.Exec(`INSERT INTO sent_attachments(sent_id,filename,content_type,size) VALUES(?,?,?,?)`,
			id, at.Filename, at.ContentType, len(at.Data))
	}
	return s.GetSent(id)
}

func (s *Store) UpdateSentAppendStatus(id int64, status string) error {
	_, err := s.db.Exec(`UPDATE sent_mails SET append_status=? WHERE id=?`, status, id)
	return err
}

const sentCols = `m.id,m.account_id,a.email,m.source,m.to_addr,m.cc_addr,m.bcc_addr,m.subject,m.body,m.message_id,m.append_status,m.sent_at`

func scanSent(row interface{ Scan(...any) error }) (*SentMail, error) {
	var m SentMail
	var to, cc, bcc string
	var sentAt int64
	err := row.Scan(&m.ID, &m.AccountID, &m.AccountMail, &m.Source, &to, &cc, &bcc,
		&m.Subject, &m.Body, &m.MessageID, &m.AppendStatus, &sentAt)
	if err != nil {
		return nil, err
	}
	m.To, m.Cc, m.Bcc = splitAddrs(to), splitAddrs(cc), splitAddrs(bcc)
	m.SentAt = time.Unix(sentAt, 0)
	return &m, nil
}

func (s *Store) sentAttachments(sentID int64) []Attachment {
	rows, err := s.db.Query(`SELECT filename,content_type,size FROM sent_attachments WHERE sent_id=? ORDER BY id`, sentID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Attachment
	for rows.Next() {
		var at Attachment
		if rows.Scan(&at.Filename, &at.ContentType, &at.Size) == nil {
			out = append(out, at)
		}
	}
	return out
}

func (s *Store) GetSent(id int64) (*SentMail, error) {
	m, err := scanSent(s.db.QueryRow(
		`SELECT `+sentCols+` FROM sent_mails m JOIN accounts a ON a.id=m.account_id WHERE m.id=?`, id))
	if err != nil {
		return nil, err
	}
	m.Attachments = s.sentAttachments(id)
	return m, nil
}

// ListSent returns sent records newest first (audit trail). Body omitted
// when withBody is false.
func (s *Store) ListSent(limit int, withBody bool) ([]*SentMail, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT `+sentCols+` FROM sent_mails m JOIN accounts a ON a.id=m.account_id
		ORDER BY m.sent_at DESC, m.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SentMail
	for rows.Next() {
		m, err := scanSent(rows)
		if err != nil {
			return nil, err
		}
		if !withBody {
			m.Body = ""
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, m := range out {
		m.Attachments = s.sentAttachments(m.ID)
	}
	return out, nil
}

var _ = sql.ErrNoRows
