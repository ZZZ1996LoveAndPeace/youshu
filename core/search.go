package core

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Advanced search syntax, shared by the web UI and MCP search_messages:
//
//	from:alice            sender name/address contains
//	to:bob@example.com    recipient contains
//	subject:账单           subject contains
//	has:attachment        only mail with attachments
//	is:unread|read|starred|unstarred
//	before:2026-12-01     date < that day (local time)
//	after:2026-12-01      date >= that day (local time)
//	account:qq.com        account email contains (or numeric account id)
//	folder:inbox          folder raw/display name or special keyword
//	                        (inbox/sent/drafts/trash/junk/archive)
//	"exact phrase"        quoted keyword phrase
//	plain words           each word must match subject/from/to/body
//
// All conditions combine with AND. Unknown key:value tokens are
// treated as plain keywords so nothing is silently dropped.

// SearchQuery is the parsed form of a search string.
type SearchQuery struct {
	Raw           string
	Terms         []string // plain keywords / quoted phrases
	From          []string
	To            []string
	Subject       []string
	HasAttachment bool
	Unread        *bool // is:unread / is:read
	Starred       *bool // is:starred / is:unstarred
	Before        *time.Time
	After         *time.Time
	Account       string
	Folder        string
}

// HasConditions reports whether any structured condition was parsed
// (as opposed to a plain keyword search).
func (q *SearchQuery) HasConditions() bool {
	return len(q.From)+len(q.To)+len(q.Subject) > 0 || q.HasAttachment ||
		q.Unread != nil || q.Starred != nil || q.Before != nil || q.After != nil ||
		q.Account != "" || q.Folder != ""
}

// HighlightTerms returns the substrings worth highlighting in results.
func (q *SearchQuery) HighlightTerms() []string {
	var out []string
	out = append(out, q.Terms...)
	out = append(out, q.Subject...)
	out = append(out, q.From...)
	return out
}

// tokenizeSearch splits on whitespace, keeping "quoted phrases" and
// key:"quoted value" together. Quotes are stripped from the result.
func tokenizeSearch(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case !inQuote && (r == ' ' || r == '\t' || r == '\n' || r == '　'):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func parseSearchDate(v string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02", "2006/01/02", "20060102"} {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("日期格式应为 YYYY-MM-DD，收到 %q", v)
}

// ParseSearchQuery parses the advanced search syntax. A malformed
// date is an error (surfaced to the user) rather than a silent
// empty result.
func ParseSearchQuery(raw string) (*SearchQuery, error) {
	q := &SearchQuery{Raw: raw}
	boolPtr := func(b bool) *bool { return &b }
	for _, tok := range tokenizeSearch(raw) {
		key, val, isKV := strings.Cut(tok, ":")
		if isKV && val != "" {
			switch strings.ToLower(key) {
			case "from":
				q.From = append(q.From, val)
				continue
			case "to":
				q.To = append(q.To, val)
				continue
			case "subject":
				q.Subject = append(q.Subject, val)
				continue
			case "has":
				if v := strings.ToLower(val); v == "attachment" || v == "attach" || v == "file" {
					q.HasAttachment = true
					continue
				}
			case "is":
				switch strings.ToLower(val) {
				case "unread", "unseen":
					q.Unread = boolPtr(true)
					continue
				case "read", "seen":
					q.Unread = boolPtr(false)
					continue
				case "starred", "flagged":
					q.Starred = boolPtr(true)
					continue
				case "unstarred", "unflagged":
					q.Starred = boolPtr(false)
					continue
				}
			case "before", "after":
				t, err := parseSearchDate(val)
				if err != nil {
					return nil, err
				}
				if strings.ToLower(key) == "before" {
					q.Before = &t
				} else {
					q.After = &t
				}
				continue
			case "account":
				q.Account = val
				continue
			case "folder", "in":
				q.Folder = val
				continue
			}
		}
		q.Terms = append(q.Terms, tok)
	}
	return q, nil
}

// likeArg builds a substring LIKE argument with wildcards escaped.
func likeArg(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// searchWhere renders the parsed query as SQL conditions over the
// messages alias m joined with accounts alias a.
func (q *SearchQuery) searchWhere() (conds []string, args []any) {
	like := func(cols []string, val string) {
		var parts []string
		for _, c := range cols {
			parts = append(parts, c+` LIKE ? ESCAPE '\'`)
			args = append(args, likeArg(val))
		}
		conds = append(conds, "("+strings.Join(parts, " OR ")+")")
	}
	for _, term := range q.Terms {
		like([]string{"m.subject", "m.from_addr", "m.from_name", "m.from_email", "m.to_addr", "m.body_text", "m.snippet"}, term)
	}
	for _, v := range q.From {
		like([]string{"m.from_addr", "m.from_name", "m.from_email"}, v)
	}
	for _, v := range q.To {
		like([]string{"m.to_addr"}, v)
	}
	for _, v := range q.Subject {
		like([]string{"m.subject"}, v)
	}
	if q.HasAttachment {
		conds = append(conds, "m.has_attach=1")
	}
	if q.Unread != nil {
		conds = append(conds, fmt.Sprintf("m.seen=%d", b2i(!*q.Unread)))
	}
	if q.Starred != nil {
		conds = append(conds, fmt.Sprintf("m.flagged=%d", b2i(*q.Starred)))
	}
	if q.Before != nil {
		conds = append(conds, "m.date<?")
		args = append(args, q.Before.Unix())
	}
	if q.After != nil {
		conds = append(conds, "m.date>=?")
		args = append(args, q.After.Unix())
	}
	if q.Account != "" {
		if id, err := strconv.ParseInt(q.Account, 10, 64); err == nil && id > 0 {
			conds = append(conds, "m.account_id=?")
			args = append(args, id)
		} else {
			like([]string{"a.email"}, q.Account)
		}
	}
	if q.Folder != "" {
		// Raw name, display name, or special-use keyword.
		conds = append(conds, `(m.folder LIKE ? ESCAPE '\' OR EXISTS (
			SELECT 1 FROM folders f WHERE f.account_id=m.account_id AND f.name=m.folder
			AND (f.display_name LIKE ? ESCAPE '\' OR f.special_use=?)))`)
		args = append(args, likeArg(q.Folder), likeArg(q.Folder), strings.ToLower(q.Folder))
	}
	return conds, args
}

// --- saved searches ---

// SavedSearch is a named search query pinned in the left nav.
type SavedSearch struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Query     string    `json:"query"`
	SortOrder int       `json:"sort_order"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func scanSavedSearch(row interface{ Scan(...any) error }) (*SavedSearch, error) {
	var s SavedSearch
	var created, updated int64
	if err := row.Scan(&s.ID, &s.Name, &s.Query, &s.SortOrder, &created, &updated); err != nil {
		return nil, err
	}
	s.CreatedAt = time.Unix(created, 0)
	s.UpdatedAt = time.Unix(updated, 0)
	return &s, nil
}

const savedSearchCols = `id,name,query,sort_order,created_at,updated_at`

func (s *Store) ListSavedSearches() ([]*SavedSearch, error) {
	rows, err := s.db.Query(`SELECT ` + savedSearchCols + ` FROM saved_searches ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SavedSearch
	for rows.Next() {
		ss, err := scanSavedSearch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ss)
	}
	return out, rows.Err()
}

// SaveSavedSearch creates or updates (by name) a saved search.
func (s *Store) SaveSavedSearch(name, query string) (*SavedSearch, error) {
	name = strings.TrimSpace(name)
	query = strings.TrimSpace(query)
	if name == "" || query == "" {
		return nil, fmt.Errorf("名称和搜索条件都不能为空")
	}
	if _, err := ParseSearchQuery(query); err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if _, err := s.db.Exec(`INSERT INTO saved_searches(name,query,sort_order,created_at,updated_at)
		VALUES(?,?,(SELECT COALESCE(MAX(sort_order),0)+1 FROM saved_searches),?,?)
		ON CONFLICT(name) DO UPDATE SET query=excluded.query, updated_at=excluded.updated_at`,
		name, query, now, now); err != nil {
		return nil, err
	}
	return scanSavedSearch(s.db.QueryRow(
		`SELECT `+savedSearchCols+` FROM saved_searches WHERE name=?`, name))
}

func (s *Store) DeleteSavedSearch(id int64) error {
	_, err := s.db.Exec(`DELETE FROM saved_searches WHERE id=?`, id)
	return err
}
