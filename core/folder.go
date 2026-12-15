package core

import (
	"database/sql"
	"encoding/base64"
	"strings"
	"time"
	"unicode/utf16"
)

// Special-use folder kinds (RFC 6154), plus "inbox".
const (
	FolderInbox   = "inbox"
	FolderSent    = "sent"
	FolderDrafts  = "drafts"
	FolderTrash   = "trash"
	FolderJunk    = "junk"
	FolderArchive = "archive"
)

// Folder is one mailbox on an account. Name is the raw IMAP name as
// returned by LIST (modified UTF-7); DisplayName is decoded for UI.
// Sync cursors are per folder: INBOX's cursor is also mirrored to
// accounts.last_uid for backward compatibility.
type Folder struct {
	ID          int64      `json:"id"`
	AccountID   int64      `json:"account_id"`
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name"`
	Delimiter   string     `json:"delimiter,omitempty"`
	Flags       string     `json:"flags,omitempty"`
	SpecialUse  string     `json:"special_use,omitempty"` // inbox|sent|drafts|trash|junk|archive|all|important|flagged
	Selectable  bool       `json:"selectable"`
	LastUID     uint32     `json:"last_uid"`
	UIDValidity uint32     `json:"uid_validity"`
	LastSyncAt  *time.Time `json:"last_sync_at,omitempty"`
	Unread      int        `json:"unread_count"`
	Total       int        `json:"total_count"`
}

// Label returns the Chinese UI label for special folders, else the
// decoded display name.
func (f *Folder) Label() string {
	switch f.SpecialUse {
	case FolderInbox:
		return "收件箱"
	case FolderSent:
		return "已发送"
	case FolderDrafts:
		return "草稿箱"
	case FolderTrash:
		return "回收站"
	case FolderJunk:
		return "垃圾邮件"
	case FolderArchive:
		return "归档"
	}
	if f.DisplayName != "" {
		return f.DisplayName
	}
	return f.Name
}

// AutoSync reports whether the folder is synced on every cycle.
// INBOX and the special folders are; user folders sync on demand
// (when opened), and virtual folders (Gmail All Mail / Important /
// Starred) never auto-sync to avoid duplicating the whole mailbox.
func (f *Folder) AutoSync() bool {
	if !f.Selectable {
		return false
	}
	switch f.SpecialUse {
	case FolderInbox, FolderSent, FolderDrafts, FolderTrash, FolderJunk, FolderArchive:
		return true
	case "all", "important", "flagged":
		return false
	}
	return false
}

var specialFlagKinds = []struct{ flag, kind string }{
	{`\Sent`, FolderSent},
	{`\Drafts`, FolderDrafts},
	{`\Trash`, FolderTrash},
	{`\Junk`, FolderJunk},
	{`\Archive`, FolderArchive},
	{`\All`, "all"},
	{`\Important`, "important"},
	{`\Flagged`, "flagged"},
}

// specialNameHints maps lowercase leaf names (decoded) to kinds, for
// servers that don't advertise RFC 6154 special-use flags (QQ/163).
var specialNameHints = map[string]string{
	"sent": FolderSent, "sent messages": FolderSent, "sent items": FolderSent,
	"已发送": FolderSent, "已发送邮件": FolderSent, "发件箱": FolderSent, "寄件備份": FolderSent,
	"drafts": FolderDrafts, "draft": FolderDrafts, "草稿箱": FolderDrafts, "草稿": FolderDrafts,
	"trash": FolderTrash, "deleted": FolderTrash, "deleted messages": FolderTrash,
	"deleted items": FolderTrash, "已删除": FolderTrash, "已删除邮件": FolderTrash,
	"回收站": FolderTrash, "垃圾箱": FolderTrash,
	"junk": FolderJunk, "spam": FolderJunk, "junk e-mail": FolderJunk,
	"垃圾邮件": FolderJunk, "广告邮件": FolderJunk,
	"archive": FolderArchive, "archives": FolderArchive, "归档": FolderArchive,
	"存档": FolderArchive, "已归档": FolderArchive,
}

// DetectSpecialUse classifies a folder from its LIST flags first,
// then from its decoded leaf name.
func DetectSpecialUse(name, flags, delimiter string) string {
	if strings.EqualFold(name, "INBOX") {
		return FolderInbox
	}
	for _, sf := range specialFlagKinds {
		if strings.Contains(flags, sf.flag) {
			return sf.kind
		}
	}
	leaf := DecodeMailboxName(name)
	if delimiter != "" {
		if i := strings.LastIndex(leaf, delimiter); i >= 0 {
			leaf = leaf[i+len(delimiter):]
		}
	}
	// Gmail-style "[Gmail]/Sent Mail" and QQ "INBOX.Sent" leaf forms.
	for _, sep := range []string{"/", "."} {
		if i := strings.LastIndex(leaf, sep); i >= 0 {
			leaf = leaf[i+1:]
		}
	}
	if kind, ok := specialNameHints[strings.ToLower(strings.TrimSpace(leaf))]; ok {
		return kind
	}
	return ""
}

// DecodeMailboxName decodes IMAP modified UTF-7 (RFC 3501 §5.1.3)
// folder names for display, e.g. "&V4NXPpCuTvY-" → "已发送".
func DecodeMailboxName(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '&' {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := strings.IndexByte(s[i:], '-')
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		chunk := s[i+1 : i+j]
		if chunk == "" {
			b.WriteByte('&')
			i += 2
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(chunk, ",", "/") + padding(len(chunk)))
		if err != nil {
			b.WriteString(s[i : i+j+1])
			i += j + 1
			continue
		}
		u16 := make([]uint16, 0, len(raw)/2)
		for k := 0; k+1 < len(raw); k += 2 {
			u16 = append(u16, uint16(raw[k])<<8|uint16(raw[k+1]))
		}
		b.WriteString(string(utf16.Decode(u16)))
		i += j + 1
	}
	return b.String()
}

func padding(n int) string {
	switch n % 4 {
	case 2:
		return "=="
	case 3:
		return "="
	}
	return ""
}

// EncodeMailboxName encodes a display name to modified UTF-7 for
// CREATE etc. ASCII printable (except &) passes through.
func EncodeMailboxName(s string) string {
	var b strings.Builder
	var run []rune
	flush := func() {
		if len(run) == 0 {
			return
		}
		u16 := utf16.Encode(run)
		raw := make([]byte, 0, len(u16)*2)
		for _, u := range u16 {
			raw = append(raw, byte(u>>8), byte(u))
		}
		enc := base64.StdEncoding.EncodeToString(raw)
		enc = strings.TrimRight(strings.ReplaceAll(enc, "/", ","), "=")
		b.WriteByte('&')
		b.WriteString(enc)
		b.WriteByte('-')
		run = nil
	}
	for _, r := range s {
		if r >= 0x20 && r <= 0x7e && r != '&' {
			flush()
			b.WriteRune(r)
		} else if r == '&' {
			flush()
			b.WriteString("&-")
		} else {
			run = append(run, r)
		}
	}
	flush()
	return b.String()
}

// --- folder storage ---

// UpsertFolders records the LIST result for an account, preserving
// per-folder sync cursors. Folders that vanished on the server are
// removed locally together with their cached messages.
func (s *Store) UpsertFolders(accountID int64, infos []FolderInfo) ([]*Folder, error) {
	seen := map[string]bool{}
	for _, fi := range infos {
		seen[fi.Name] = true
		special := DetectSpecialUse(fi.Name, fi.Flags, fi.Delimiter)
		selectable := !strings.Contains(fi.Flags, `\Noselect`)
		_, err := s.db.Exec(`INSERT INTO folders(account_id,name,display_name,delimiter,flags,special_use,selectable)
			VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(account_id,name) DO UPDATE SET
				display_name=excluded.display_name, delimiter=excluded.delimiter,
				flags=excluded.flags, special_use=excluded.special_use,
				selectable=excluded.selectable`,
			accountID, fi.Name, DecodeMailboxName(fi.Name), fi.Delimiter, fi.Flags, special, b2i(selectable))
		if err != nil {
			return nil, err
		}
	}
	// Prune folders the server no longer lists (never INBOX).
	existing, err := s.ListFolders(accountID)
	if err != nil {
		return nil, err
	}
	for _, f := range existing {
		if !seen[f.Name] && f.Name != "INBOX" {
			s.db.Exec(`DELETE FROM messages WHERE account_id=? AND folder=?`, accountID, f.Name)
			s.db.Exec(`DELETE FROM folders WHERE id=?`, f.ID)
		}
	}
	return s.ListFolders(accountID)
}

func scanFolder(row interface{ Scan(...any) error }) (*Folder, error) {
	var f Folder
	var selectable int
	var lastSync sql.NullInt64
	err := row.Scan(&f.ID, &f.AccountID, &f.Name, &f.DisplayName, &f.Delimiter,
		&f.Flags, &f.SpecialUse, &selectable, &f.LastUID, &f.UIDValidity, &lastSync,
		&f.Unread, &f.Total)
	if err != nil {
		return nil, err
	}
	f.Selectable = selectable == 1
	if lastSync.Valid {
		t := time.Unix(lastSync.Int64, 0)
		f.LastSyncAt = &t
	}
	return &f, nil
}

const folderCols = `f.id,f.account_id,f.name,f.display_name,f.delimiter,f.flags,f.special_use,
	f.selectable,f.last_uid,f.uid_validity,f.last_sync_at,
	(SELECT COUNT(*) FROM messages m WHERE m.account_id=f.account_id AND m.folder=f.name AND m.seen=0 AND m.deleted=0),
	(SELECT COUNT(*) FROM messages m WHERE m.account_id=f.account_id AND m.folder=f.name AND m.deleted=0)`

// ListFolders returns folders for one account (0 = all accounts),
// INBOX first, then special folders, then alphabetical.
func (s *Store) ListFolders(accountID int64) ([]*Folder, error) {
	q := `SELECT ` + folderCols + ` FROM folders f`
	var args []any
	if accountID > 0 {
		q += ` WHERE f.account_id=?`
		args = append(args, accountID)
	}
	q += ` ORDER BY f.account_id,
		CASE f.special_use WHEN 'inbox' THEN 0 WHEN 'sent' THEN 1 WHEN 'drafts' THEN 2
		WHEN 'archive' THEN 3 WHEN 'junk' THEN 4 WHEN 'trash' THEN 5 ELSE 6 END,
		f.display_name`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Folder
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetFolder returns one folder by raw name.
func (s *Store) GetFolder(accountID int64, name string) (*Folder, error) {
	return scanFolder(s.db.QueryRow(`SELECT `+folderCols+`
		FROM folders f WHERE f.account_id=? AND f.name=?`, accountID, name))
}

// SpecialFolder returns the folder of the given special-use kind.
func (s *Store) SpecialFolder(accountID int64, kind string) (*Folder, error) {
	return scanFolder(s.db.QueryRow(`SELECT `+folderCols+`
		FROM folders f WHERE f.account_id=? AND f.special_use=? AND f.selectable=1
		ORDER BY f.id LIMIT 1`, accountID, kind))
}

// UpdateFolderSyncState stores a folder's sync cursor. INBOX is also
// mirrored to the account row for backward compatibility.
func (s *Store) UpdateFolderSyncState(accountID int64, name string, lastUID, uidValidity uint32) error {
	if _, err := s.db.Exec(`INSERT INTO folders(account_id,name,display_name,special_use,last_uid,uid_validity,last_sync_at)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(account_id,name) DO UPDATE SET last_uid=excluded.last_uid,
			uid_validity=excluded.uid_validity, last_sync_at=excluded.last_sync_at`,
		accountID, name, DecodeMailboxName(name), DetectSpecialUse(name, "", ""),
		lastUID, uidValidity, time.Now().Unix()); err != nil {
		return err
	}
	if name == "INBOX" {
		_, err := s.db.Exec(`UPDATE accounts SET last_uid=?, uid_validity=?, last_sync_at=?, last_error='' WHERE id=?`,
			lastUID, uidValidity, time.Now().Unix(), accountID)
		return err
	}
	return nil
}

// FolderMessageUIDs returns local UIDs cached for a folder.
func (s *Store) FolderMessageUIDs(accountID int64, folder string) (map[uint32]int64, error) {
	rows, err := s.db.Query(`SELECT uid,id FROM messages WHERE account_id=? AND folder=?`, accountID, folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uint32]int64{}
	for rows.Next() {
		var uid uint32
		var id int64
		if err := rows.Scan(&uid, &id); err != nil {
			return nil, err
		}
		out[uid] = id
	}
	return out, rows.Err()
}

// EnsureLocalFolders creates the local-only folders a POP3 account
// organizes into (POP3 has no server folders): INBOX plus Trash and
// Archive for local delete/archive/move. Existing rows (e.g. from a
// previous IMAP life) are kept as-is.
func (s *Store) EnsureLocalFolders(accountID int64) error {
	for _, f := range []struct{ name, special string }{
		{"INBOX", FolderInbox},
		{"Trash", FolderTrash},
		{"Archive", FolderArchive},
	} {
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO folders(account_id,name,display_name,special_use,selectable)
			VALUES(?,?,?,?,1)`, accountID, f.name, f.name, f.special); err != nil {
			return err
		}
	}
	return nil
}
