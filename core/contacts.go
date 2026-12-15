package core

import (
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"net/mail"
	"sort"
	"strings"
	"time"
)

// Address book (v0.7): contacts with name/email/note/group, manual
// CRUD, one-click extraction from mail history by correspondence
// frequency, and CSV import/export. Reading contacts over MCP needs
// the dedicated contacts:read permission (never implied by mail
// permissions or legacy scopes).

type Contact struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	Email         string     `json:"email"`
	Note          string     `json:"note,omitempty"`
	Group         string     `json:"group,omitempty"`
	Source        string     `json:"source"` // manual | extracted | imported
	Frequency     int        `json:"frequency,omitempty"`
	LastContactAt *time.Time `json:"last_contact_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

func normalizeContact(c *Contact) error {
	c.Name = strings.TrimSpace(c.Name)
	c.Email = strings.TrimSpace(strings.ToLower(c.Email))
	c.Note = strings.TrimSpace(c.Note)
	c.Group = strings.TrimSpace(c.Group)
	if c.Email == "" || !strings.Contains(c.Email, "@") {
		return fmt.Errorf("联系人邮箱无效: %q", c.Email)
	}
	if _, err := mail.ParseAddress(c.Email); err != nil {
		return fmt.Errorf("联系人邮箱无效: %q", c.Email)
	}
	if c.Name == "" {
		c.Name = c.Email
	}
	if c.Source == "" {
		c.Source = "manual"
	}
	return nil
}

func scanContact(row interface{ Scan(...any) error }) (*Contact, error) {
	var c Contact
	var last sql.NullInt64
	var created, updated int64
	err := row.Scan(&c.ID, &c.Name, &c.Email, &c.Note, &c.Group, &c.Source,
		&c.Frequency, &last, &created, &updated)
	if err != nil {
		return nil, err
	}
	if last.Valid && last.Int64 > 0 {
		t := time.Unix(last.Int64, 0)
		c.LastContactAt = &t
	}
	c.CreatedAt = time.Unix(created, 0)
	c.UpdatedAt = time.Unix(updated, 0)
	return &c, nil
}

const contactCols = `id,name,email,note,group_name,source,frequency,last_contact_at,created_at,updated_at`

// ListContacts returns contacts, optionally filtered by a search
// query (name/email/note/group substring) and/or group.
func (s *Store) ListContacts(query, group string) ([]*Contact, error) {
	where := []string{"1=1"}
	var args []any
	if q := strings.TrimSpace(query); q != "" {
		where = append(where, `(name LIKE ? OR email LIKE ? OR note LIKE ? OR group_name LIKE ?)`)
		like := "%" + q + "%"
		args = append(args, like, like, like, like)
	}
	if g := strings.TrimSpace(group); g != "" {
		where = append(where, `group_name=?`)
		args = append(args, g)
	}
	rows, err := s.db.Query(`SELECT `+contactCols+` FROM contacts WHERE `+
		strings.Join(where, " AND ")+` ORDER BY frequency DESC, name COLLATE NOCASE, email`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Contact
	for rows.Next() {
		c, err := scanContact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SearchContacts is the MCP/autocomplete search (name/email/group).
func (s *Store) SearchContacts(query string, limit int) ([]*Contact, error) {
	contacts, err := s.ListContacts(query, "")
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(contacts) > limit {
		contacts = contacts[:limit]
	}
	return contacts, nil
}

// ContactGroups returns distinct non-empty group names.
func (s *Store) ContactGroups() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT group_name FROM contacts
		WHERE group_name<>'' ORDER BY group_name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) GetContact(id int64) (*Contact, error) {
	return scanContact(s.db.QueryRow(`SELECT `+contactCols+` FROM contacts WHERE id=?`, id))
}

func (s *Store) GetContactByEmail(email string) (*Contact, error) {
	return scanContact(s.db.QueryRow(`SELECT `+contactCols+` FROM contacts WHERE email=?`,
		strings.ToLower(strings.TrimSpace(email))))
}

// SaveContact inserts (ID=0) or updates a contact. Email is unique
// (case-insensitive); duplicates are rejected with a clear error.
func (s *Store) SaveContact(c *Contact) (*Contact, error) {
	if err := normalizeContact(c); err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if c.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO contacts(name,email,note,group_name,source,frequency,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?)`,
			c.Name, c.Email, c.Note, c.Group, c.Source, c.Frequency, now, now)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return nil, fmt.Errorf("该邮箱已在通讯录中: %s", c.Email)
			}
			return nil, err
		}
		c.ID, _ = res.LastInsertId()
	} else {
		res, err := s.db.Exec(`UPDATE contacts SET name=?,email=?,note=?,group_name=?,updated_at=? WHERE id=?`,
			c.Name, c.Email, c.Note, c.Group, now, c.ID)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return nil, fmt.Errorf("该邮箱已在通讯录中: %s", c.Email)
			}
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("联系人不存在")
		}
	}
	return s.GetContact(c.ID)
}

func (s *Store) DeleteContact(id int64) error {
	res, err := s.db.Exec(`DELETE FROM contacts WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("联系人不存在")
	}
	return nil
}

// ContactExtractReport summarizes a history extraction run.
type ContactExtractReport struct {
	Scanned int `json:"scanned"` // distinct correspondents found
	Added   int `json:"added"`   // newly created contacts
	Updated int `json:"updated"` // existing contacts refreshed (freq/name)
	Skipped int `json:"skipped"` // own addresses / invalid
	Limit   int `json:"limit"`
}

// ExtractContacts scans mail history (senders + recipients of
// received mail, recipients of sent mail), ranks correspondents by
// frequency, and upserts the top `limit` as contacts. Own account
// addresses are excluded. Existing contacts keep their note/group;
// frequency and last-contact time are refreshed, and a missing
// display name is filled in.
func (s *Store) ExtractContacts(limit int) (*ContactExtractReport, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	own := map[string]bool{}
	if accounts, err := s.ListAccounts(); err == nil {
		for _, a := range accounts {
			own[strings.ToLower(a.Email)] = true
		}
	}
	type agg struct {
		name  string
		count int
		last  int64
	}
	byEmail := map[string]*agg{}
	skipped := 0
	add := func(name, email string, date int64) {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" || !strings.Contains(email, "@") {
			return
		}
		if own[email] {
			skipped++
			return
		}
		a := byEmail[email]
		if a == nil {
			a = &agg{}
			byEmail[email] = a
		}
		a.count++
		if date > a.last {
			a.last = date
		}
		if name = strings.TrimSpace(name); name != "" && name != email && a.name == "" {
			a.name = name
		}
	}
	// Received mail: sender + recipients.
	rows, err := s.db.Query(`SELECT from_name, from_email, to_addr, date FROM messages WHERE deleted=0`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var fromName, fromEmail, to string
		var date int64
		if err := rows.Scan(&fromName, &fromEmail, &to, &date); err != nil {
			rows.Close()
			return nil, err
		}
		add(fromName, fromEmail, date)
		for _, addr := range parseAddressHeader(to) {
			add(addr.Name, addr.Address, date)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Sent mail: to/cc recipients (stored comma-separated addresses).
	sentRows, err := s.db.Query(`SELECT to_addr, cc_addr, sent_at FROM sent_mails`)
	if err == nil {
		for sentRows.Next() {
			var to, cc string
			var sentAt int64
			if err := sentRows.Scan(&to, &cc, &sentAt); err != nil {
				break
			}
			for _, list := range []string{to, cc} {
				for _, addr := range parseAddressHeader(list) {
					add(addr.Name, addr.Address, sentAt)
				}
			}
		}
		sentRows.Close()
	}

	type cand struct {
		email string
		agg   *agg
	}
	var cands []cand
	for email, a := range byEmail {
		cands = append(cands, cand{email, a})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].agg.count != cands[j].agg.count {
			return cands[i].agg.count > cands[j].agg.count
		}
		return cands[i].agg.last > cands[j].agg.last
	})
	report := &ContactExtractReport{Scanned: len(cands), Skipped: skipped, Limit: limit}
	if len(cands) > limit {
		cands = cands[:limit]
	}
	now := time.Now().Unix()
	for _, c := range cands {
		existing, err := s.GetContactByEmail(c.email)
		if err == nil && existing != nil {
			name := existing.Name
			if (name == "" || name == existing.Email) && c.agg.name != "" {
				name = c.agg.name
			}
			if _, err := s.db.Exec(`UPDATE contacts SET name=?,frequency=?,last_contact_at=?,updated_at=? WHERE id=?`,
				name, c.agg.count, c.agg.last, now, existing.ID); err != nil {
				return report, err
			}
			report.Updated++
			continue
		}
		name := c.agg.name
		if name == "" {
			name = c.email
		}
		if _, err := s.db.Exec(`INSERT INTO contacts(name,email,note,group_name,source,frequency,last_contact_at,created_at,updated_at)
			VALUES(?,?,?,'','extracted',?,?,?,?)`,
			name, c.email, "", c.agg.count, c.agg.last, now, now); err != nil {
			return report, err
		}
		report.Added++
	}
	return report, nil
}

// parseAddressHeader parses a To/Cc header into addresses, tolerating
// bare comma-separated address lists (sent_mails storage format).
func parseAddressHeader(raw string) []*mail.Address {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if list, err := mail.ParseAddressList(raw); err == nil {
		return list
	}
	var out []*mail.Address
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '，' || r == '；'
	}) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if a, err := mail.ParseAddress(part); err == nil {
			out = append(out, a)
		} else if strings.Contains(part, "@") && !strings.ContainsAny(part, " \t<>") {
			out = append(out, &mail.Address{Address: part})
		}
	}
	return out
}

// --- CSV import/export ---
//
// Format: header row name,email,note,group (Chinese 姓名/邮箱/备注/分组
// also accepted on import). UTF-8; a BOM is written on export so
// Excel opens Chinese correctly, and stripped on import.

// ExportContactsCSV writes all contacts as CSV.
func (s *Store) ExportContactsCSV(w io.Writer) error {
	contacts, err := s.ListContacts("", "")
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte("\xef\xbb\xbf")); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"name", "email", "note", "group"}); err != nil {
		return err
	}
	for _, c := range contacts {
		if err := cw.Write([]string{c.Name, c.Email, c.Note, c.Group}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// ContactImportReport summarizes a CSV import.
type ContactImportReport struct {
	Added   int      `json:"added"`
	Updated int      `json:"updated"`
	Skipped int      `json:"skipped"`
	Errors  []string `json:"errors,omitempty"`
}

// ImportContactsCSV imports contacts from CSV. Existing emails are
// updated (name/note/group overwritten when non-empty in the file),
// new emails are created with source=imported. Bad rows are
// skipped and reported, never aborting the whole import.
func (s *Store) ImportContactsCSV(r io.Reader) (*ContactImportReport, error) {
	data, err := io.ReadAll(io.LimitReader(r, 5<<20))
	if err != nil {
		return nil, err
	}
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true
	records, err := cr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("CSV 解析失败: %v", err)
	}
	report := &ContactImportReport{}
	// Column mapping from header when present; else name,email,note,group.
	col := map[string]int{"name": 0, "email": 1, "note": 2, "group": 3}
	start := 0
	if len(records) > 0 {
		header := map[string]int{}
		isHeader := false
		for i, cell := range records[0] {
			switch strings.ToLower(strings.TrimSpace(cell)) {
			case "name", "姓名", "联系人":
				header["name"], isHeader = i, true
			case "email", "邮箱", "邮件", "e-mail":
				header["email"], isHeader = i, true
			case "note", "备注":
				header["note"], isHeader = i, true
			case "group", "分组", "组别":
				header["group"], isHeader = i, true
			}
		}
		if isHeader {
			if _, ok := header["email"]; !ok {
				return nil, fmt.Errorf("CSV 表头缺少 email/邮箱 列")
			}
			col = header
			start = 1
		}
	}
	get := func(rec []string, key string) string {
		if i, ok := col[key]; ok && i < len(rec) {
			return strings.TrimSpace(rec[i])
		}
		return ""
	}
	for ln, rec := range records[start:] {
		email := strings.ToLower(get(rec, "email"))
		if email == "" {
			report.Skipped++
			continue
		}
		c := &Contact{Name: get(rec, "name"), Email: email,
			Note: get(rec, "note"), Group: get(rec, "group"), Source: "imported"}
		if err := normalizeContact(c); err != nil {
			report.Skipped++
			report.Errors = append(report.Errors, fmt.Sprintf("第 %d 行: %v", start+ln+1, err))
			continue
		}
		if existing, err := s.GetContactByEmail(email); err == nil && existing != nil {
			// Overwrite only fields the file provides.
			if c.Name != "" && c.Name != c.Email {
				existing.Name = c.Name
			}
			if c.Note != "" {
				existing.Note = c.Note
			}
			if c.Group != "" {
				existing.Group = c.Group
			}
			if _, err := s.SaveContact(existing); err != nil {
				report.Skipped++
				report.Errors = append(report.Errors, fmt.Sprintf("第 %d 行: %v", start+ln+1, err))
				continue
			}
			report.Updated++
			continue
		}
		if _, err := s.SaveContact(c); err != nil {
			report.Skipped++
			report.Errors = append(report.Errors, fmt.Sprintf("第 %d 行: %v", start+ln+1, err))
			continue
		}
		report.Added++
	}
	return report, nil
}
