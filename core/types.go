// Package core is the platform-independent heart of YouShu: accounts,
// IMAP sync, local storage and search. It must not depend on any
// packaging/platform concerns (fnOS, desktop, mobile shells live elsewhere).
package core

import "time"

// HistoryRange selects how much history to sync when an account is added.
type HistoryRange string

const (
	HistoryAll HistoryRange = "all"
	History90d HistoryRange = "90d"
	History30d HistoryRange = "30d"
	HistoryNew HistoryRange = "new" // only mail arriving after setup
)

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
	ID           int64        `json:"id"`
	Email        string       `json:"email"`
	Provider     string       `json:"provider"` // qq | 163 | gmail | custom
	IMAPHost     string       `json:"imap_host"`
	IMAPPort     int          `json:"imap_port"`
	HistoryRange HistoryRange `json:"history_range"`
	LastUID      uint32       `json:"last_uid"`
	LastSyncAt   *time.Time   `json:"last_sync_at,omitempty"`
	LastError    string       `json:"last_error,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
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
	HasAttach   bool      `json:"has_attachments"`
	Size        int       `json:"size"`
}

// ProviderPreset returns IMAP host/port for known providers.
func ProviderPreset(provider, email string) (host string, port int) {
	switch provider {
	case "qq":
		return "imap.qq.com", 993
	case "163":
		return "imap.163.com", 993
	case "gmail":
		return "imap.gmail.com", 993
	}
	// guess from domain
	for i := len(email) - 1; i >= 0; i-- {
		if email[i] == '@' {
			domain := email[i+1:]
			switch domain {
			case "qq.com", "foxmail.com":
				return "imap.qq.com", 993
			case "163.com", "126.com", "yeah.net":
				return "imap.163.com", 993
			case "gmail.com", "googlemail.com":
				return "imap.gmail.com", 993
			}
			return "imap." + domain, 993
		}
	}
	return "", 993
}

func GuessProvider(email string) string {
	for i := len(email) - 1; i >= 0; i-- {
		if email[i] == '@' {
			switch email[i+1:] {
			case "qq.com", "foxmail.com":
				return "qq"
			case "163.com", "126.com", "yeah.net":
				return "163"
			case "gmail.com", "googlemail.com":
				return "gmail"
			}
		}
	}
	return "custom"
}
