// Package core is the platform-independent heart of YouShu: accounts,
// IMAP (polling + IDLE) / POP3 sync, local storage, search and the
// new-mail event interface (webhook/SSE consumers live in web/packaging
// layers). It must not depend on any packaging/platform concerns
// (fnOS, desktop, mobile shells live elsewhere).
package core

import (
	"strings"
	"time"
)

// Version is the current YouShu release version.
const Version = "0.9.4"

// Receiving protocols.
const (
	ProtocolIMAP = "imap"
	ProtocolPOP3 = "pop3"
)

// POP3 server-copy deletion policies. The default (never) is the
// read-only safe mode: YouShu never deletes mail on the POP3 server.
// POP3DeleteAfterDownload deletes the server copy after a message has
// been downloaded and stored locally — other clients will then no
// longer see it, so the UI warns explicitly before enabling it.
const (
	POP3DeleteNever         = "never"
	POP3DeleteAfterDownload = "after_download"
)

// HistoryRange selects how much history to sync. Chosen when the
// account is added and adjustable afterwards in the edit form:
// widening backfills older mail on the next sync (deduped against
// what is already stored); narrowing never deletes local mail, it
// only stops future backfill. The window is anchored at the
// account's creation time (Since(CreatedAt)); mail arriving after
// setup always syncs regardless of the range.
type HistoryRange string

const (
	HistoryAll HistoryRange = "all"
	History90d HistoryRange = "90d"
	History30d HistoryRange = "30d"
	HistoryNew HistoryRange = "new" // only mail arriving after setup
)

// Rank orders ranges by width (new < 30d < 90d < all); -1 if invalid.
func (h HistoryRange) Rank() int {
	switch h {
	case HistoryNew:
		return 0
	case History30d:
		return 1
	case History90d:
		return 2
	case HistoryAll:
		return 3
	}
	return -1
}

// Valid reports whether h is a known history range.
func (h HistoryRange) Valid() bool { return h.Rank() >= 0 }

// WiderThan reports whether h covers strictly more history than o.
func (h HistoryRange) WiderThan(o HistoryRange) bool {
	return h.Valid() && o.Valid() && h.Rank() > o.Rank()
}

func (h HistoryRange) Since(now time.Time) (time.Time, bool) {
	switch h {
	case History90d:
		return now.AddDate(0, 0, -90), true
	case History30d:
		return now.AddDate(0, 0, -30), true
	case HistoryNew:
		return now, true
	default:
		return time.Time{}, false
	}
}

type Account struct {
	ID           int64  `json:"id"`
	Email        string `json:"email"`
	DisplayName  string `json:"display_name,omitempty"` // sender name for outgoing mail
	Provider     string `json:"provider"`               // qq | 163 | gmail | exmail | telecom | aliyun | custom
	Protocol     string `json:"protocol"`               // imap | pop3
	IMAPHost     string `json:"imap_host"`
	IMAPPort     int    `json:"imap_port"`
	IMAPSecurity string `json:"imap_security"` // ssl | starttls | none
	// IdleEnabled keeps a long-lived IMAP IDLE connection on INBOX for
	// real-time new-mail detection (IMAP accounts only; servers without
	// the IDLE capability fall back to polling automatically).
	IdleEnabled bool `json:"idle_enabled"`
	// POP3 receiving server (protocol=pop3). Read/star/move organize
	// state for POP3 accounts is local-only; nothing syncs back.
	POP3Host         string `json:"pop3_host,omitempty"`
	POP3Port         int    `json:"pop3_port,omitempty"`
	POP3Security     string `json:"pop3_security,omitempty"`      // ssl | starttls | none
	POP3DeletePolicy string `json:"pop3_delete_policy,omitempty"` // never (default) | after_download
	SMTPHost         string `json:"smtp_host,omitempty"`
	SMTPPort         int    `json:"smtp_port,omitempty"`
	SMTPSecurity     string `json:"smtp_security,omitempty"`
	// SyncIntervalMin is the per-account polling interval in minutes.
	SyncIntervalMin int          `json:"sync_interval_min"`
	Signature       string       `json:"signature,omitempty"`   // per-account outgoing signature (reserved for sending)
	DefaultBCC      string       `json:"default_bcc,omitempty"` // per-account default BCC (reserved for sending)
	HistoryRange    HistoryRange `json:"history_range"`
	// HistoryBackfill is set when the range was widened after setup:
	// cursor-0 syncs then skip UIDs already stored locally instead
	// of re-downloading them (backfill only fetches what's missing).
	HistoryBackfill bool   `json:"-"`
	LastUID         uint32 `json:"last_uid"`
	LastSyncAt      *time.Time   `json:"last_sync_at,omitempty"`
	// LastNewMailAt is when a sync last brought genuinely new INBOX
	// mail (for the sync-status display); nil if never since v0.6.
	LastNewMailAt *time.Time `json:"last_new_mail_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// IsPOP3 reports whether the account receives via POP3 (local-only
// organize semantics, no server folders/flags).
func (a *Account) IsPOP3() bool { return a.Protocol == ProtocolPOP3 }

// AccountInput carries editable account fields from UI/API layers.
// AuthCode empty on update means "keep the stored one".
type AccountInput struct {
	Email        string
	DisplayName  string
	Provider     string
	Protocol     string
	IMAPHost     string
	IMAPPort     int
	IMAPSecurity string
	// IdleEnabled nil = default (on for new accounts, keep existing
	// value on update).
	IdleEnabled      *bool
	POP3Host         string
	POP3Port         int
	POP3Security     string
	POP3DeletePolicy string
	SMTPHost         string
	SMTPPort         int
	SMTPSecurity     string
	SyncIntervalMin  int
	Signature        string
	DefaultBCC       string
	HistoryRange     HistoryRange
	AuthCode         string
}

type Message struct {
	ID          int64     `json:"id"`
	AccountID   int64     `json:"account_id"`
	AccountMail string    `json:"account_email,omitempty"`
	Folder      string    `json:"folder"`
	UID         uint32    `json:"uid"`
	MessageID   string    `json:"message_id,omitempty"`
	Subject     string    `json:"subject"`
	From        string    `json:"from"`
	FromName    string    `json:"from_name,omitempty"`
	FromEmail   string    `json:"from_email,omitempty"`
	To          string    `json:"to,omitempty"`
	Date        time.Time `json:"date"`
	Snippet     string    `json:"snippet,omitempty"`
	BodyText    string    `json:"body_text,omitempty"`
	BodyHTML    string    `json:"body_html,omitempty"`
	Seen        bool      `json:"seen"`
	Flagged     bool      `json:"flagged"`
	Deleted     bool      `json:"deleted,omitempty"` // \Deleted on server, hidden locally
	HasAttach   bool      `json:"has_attachments"`
	Size        int       `json:"size"`
	// POP3UIDL is the server UIDL for POP3-downloaded mail (dedup key;
	// empty for IMAP mail). UID is then a locally assigned sequence.
	POP3UIDL    string           `json:"pop3_uidl,omitempty"`
	Attachments []AttachmentMeta `json:"attachments,omitempty"`
}

// AttachmentMeta describes one MIME attachment part. The bytes are not
// stored during sync; they are fetched on demand (BODY.PEEK[part])
// when the user downloads, then cached on disk.
type AttachmentMeta struct {
	ID          int64  `json:"id,omitempty"`
	MessageID   int64  `json:"message_id,omitempty"`
	PartID      string `json:"part_id"` // IMAP body section, e.g. "2" or "1.2"
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Size        int    `json:"size"` // decoded size in bytes (best effort)
	Encoding    string `json:"encoding,omitempty"`
	Inline      bool   `json:"inline,omitempty"`
}

// Provider describes a known mail provider's server presets and the
// auth-code guidance shown in the account form.
type Provider struct {
	ID           string
	Name         string
	IMAPHost     string
	IMAPPort     int
	IMAPSecurity string
	POP3Host     string
	POP3Port     int
	POP3Security string
	SMTPHost     string
	SMTPPort     int
	SMTPSecurity string
	AuthHint     string // how to obtain an auth code / app password
	Domains      []string
}

// Providers is the preset list offered in the account form.
var Providers = []Provider{
	{ID: "qq", Name: "QQ 邮箱", IMAPHost: "imap.qq.com", IMAPPort: 993, IMAPSecurity: "ssl",
		POP3Host: "pop.qq.com", POP3Port: 995, POP3Security: "ssl",
		SMTPHost: "smtp.qq.com", SMTPPort: 465, SMTPSecurity: "ssl",
		AuthHint: "QQ 邮箱网页版 → 设置 → 账户 → POP3/IMAP/SMTP 服务：开启服务后按提示短信验证，生成 16 位授权码（不是 QQ 密码）。",
		Domains:  []string{"qq.com", "foxmail.com"}},
	{ID: "163", Name: "网易邮箱", IMAPHost: "imap.163.com", IMAPPort: 993, IMAPSecurity: "ssl",
		POP3Host: "pop.163.com", POP3Port: 995, POP3Security: "ssl",
		SMTPHost: "smtp.163.com", SMTPPort: 465, SMTPSecurity: "ssl",
		AuthHint: "163 邮箱网页版 → 设置 → POP3/SMTP/IMAP：开启 IMAP 服务并设置客户端授权密码，授权码即该授权密码（不是登录密码）。126/yeah 域名会自动换用对应服务器。",
		Domains:  []string{"163.com", "126.com", "yeah.net"}},
	{ID: "gmail", Name: "Gmail", IMAPHost: "imap.gmail.com", IMAPPort: 993, IMAPSecurity: "ssl",
		POP3Host: "pop.gmail.com", POP3Port: 995, POP3Security: "ssl",
		SMTPHost: "smtp.gmail.com", SMTPPort: 465, SMTPSecurity: "ssl",
		AuthHint: "Google 账号 → 安全 → 两步验证 → 应用专用密码：为「邮件」生成 16 位应用专用密码；同时在 Gmail 设置里开启 IMAP。",
		Domains:  []string{"gmail.com", "googlemail.com"}},
	{ID: "exmail", Name: "腾讯企业邮箱", IMAPHost: "imap.exmail.qq.com", IMAPPort: 993, IMAPSecurity: "ssl",
		POP3Host: "pop.exmail.qq.com", POP3Port: 995, POP3Security: "ssl",
		SMTPHost: "smtp.exmail.qq.com", SMTPPort: 465, SMTPSecurity: "ssl",
		AuthHint: "腾讯企业邮箱网页版 → 设置 → 客户端设置：开启 IMAP/SMTP，并按提示生成客户端专用密码（若管理员开启了安全登录）。",
		Domains:  []string{}},
	{ID: "telecom", Name: "电信邮箱", IMAPHost: "imap.chinatelecom.cn", IMAPPort: 993, IMAPSecurity: "ssl",
		SMTPHost: "smtp.chinatelecom.cn", SMTPPort: 465, SMTPSecurity: "ssl",
		AuthHint: "189 邮箱网页版 → 设置 → POP3/IMAP/SMTP：开启 IMAP 服务；如启用了客户端授权码，请使用授权码登录。",
		Domains:  []string{"189.cn"}},
	{ID: "aliyun", Name: "阿里邮箱", IMAPHost: "imap.qiye.aliyun.com", IMAPPort: 993, IMAPSecurity: "ssl",
		POP3Host: "pop.qiye.aliyun.com", POP3Port: 995, POP3Security: "ssl",
		SMTPHost: "smtp.qiye.aliyun.com", SMTPPort: 465, SMTPSecurity: "ssl",
		AuthHint: "阿里企业邮箱网页版 → 设置 → 客户端设置：开启 IMAP/SMTP；若开启三方客户端安全密码，请在账号安全里生成专用密码。",
		Domains:  []string{}},
	{ID: "custom", Name: "自定义邮箱",
		AuthHint: "向邮箱服务商确认 IMAP 服务器、端口与加密方式；多数服务商要求使用授权码/应用专用密码而非登录密码。",
		Domains:  []string{}},
}

// ProviderByID returns the preset for an ID, or the custom preset.
func ProviderByID(id string) Provider {
	for _, p := range Providers {
		if p.ID == id {
			return p
		}
	}
	return Providers[len(Providers)-1]
}

func emailDomain(email string) string {
	if i := strings.LastIndex(email, "@"); i >= 0 {
		return strings.ToLower(email[i+1:])
	}
	return ""
}

// GuessProvider infers the provider from the email domain.
func GuessProvider(email string) string {
	domain := emailDomain(email)
	for _, p := range Providers {
		for _, d := range p.Domains {
			if domain == d {
				return p.ID
			}
		}
	}
	return "custom"
}

// ProviderPreset returns IMAP host/port for known providers.
// For netease domains other than 163.com the matching host is used.
func ProviderPreset(provider, email string) (host string, port int) {
	p := ProviderByID(provider)
	if p.IMAPHost != "" {
		host, port = p.IMAPHost, p.IMAPPort
		if provider == "163" {
			switch emailDomain(email) {
			case "126.com":
				host = "imap.126.com"
			case "yeah.net":
				host = "imap.yeah.net"
			}
		}
		return host, port
	}
	if domain := emailDomain(email); domain != "" {
		return "imap." + domain, 993
	}
	return "", 993
}

// POP3Preset returns POP3 host/port for known providers (995 SSL).
// For netease domains other than 163.com the matching host is used.
func POP3Preset(provider, email string) (host string, port int) {
	p := ProviderByID(provider)
	if p.POP3Host != "" {
		host, port = p.POP3Host, p.POP3Port
		if provider == "163" {
			switch emailDomain(email) {
			case "126.com":
				host = "pop.126.com"
			case "yeah.net":
				host = "pop.yeah.net"
			}
		}
		return host, port
	}
	if domain := emailDomain(email); domain != "" {
		return "pop." + domain, 995
	}
	return "", 995
}

// SMTPPreset returns SMTP host/port for known providers.
func SMTPPreset(provider, email string) (host string, port int) {
	p := ProviderByID(provider)
	if p.SMTPHost != "" {
		host, port = p.SMTPHost, p.SMTPPort
		if provider == "163" {
			switch emailDomain(email) {
			case "126.com":
				host = "smtp.126.com"
			case "yeah.net":
				host = "smtp.yeah.net"
			}
		}
		return host, port
	}
	if domain := emailDomain(email); domain != "" {
		return "smtp." + domain, 465
	}
	return "", 465
}
