package core

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

// Inbox classification rules (v0.7).
//
// Rules run in sort order on genuinely new INBOX mail right after
// sync stores it and before the new-mail notification is emitted,
// so the skip_notify action can suppress the webhook/SSE event.
// History imports never run rules; existing mail is only touched by
// the explicit manual run (ApplyRuleToExisting), whose scope the UI
// states up front.
//
// Action execution order within one rule is fixed regardless of the
// order actions were picked: skip_notify → mark_read → star →
// terminal (move/archive/delete). A terminal action ends rule
// processing for that message (it has been classified away), so
// later rules do not see it. Failures are recorded in rule_logs and
// never block sync.

// Rule match modes.
const (
	RuleMatchAll = "all" // every condition must hold
	RuleMatchAny = "any" // at least one condition holds
)

// Rule condition fields.
const (
	CondFromContains    = "from_contains"
	CondFromEquals      = "from_equals"
	CondSubjectContains = "subject_contains"
	CondBodyContains    = "body_contains"
	CondAccountID       = "account_id"     // value: account id
	CondHasAttachment   = "has_attachment" // value: "1" has / "0" has not
)

// Rule action types.
const (
	ActionMove       = "move" // Folder: raw/display name or keyword
	ActionMarkRead   = "mark_read"
	ActionStar       = "star"
	ActionArchive    = "archive"
	ActionDelete     = "delete" // to trash (same semantics as UI delete)
	ActionSkipNotify = "skip_notify"
)

type RuleCondition struct {
	Field string `json:"field"`
	Value string `json:"value"`
}

type RuleAction struct {
	Type   string `json:"type"`
	Folder string `json:"folder,omitempty"` // move destination reference
}

type Rule struct {
	ID         int64           `json:"id"`
	Name       string          `json:"name"`
	Enabled    bool            `json:"enabled"`
	SortOrder  int             `json:"sort_order"`
	MatchMode  string          `json:"match_mode"` // all | any
	Conditions []RuleCondition `json:"conditions"`
	Actions    []RuleAction    `json:"actions"`
	HitCount   int64           `json:"hit_count"`
	LastHitAt  *time.Time      `json:"last_hit_at,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// RuleLog is one recorded rule execution failure.
type RuleLog struct {
	ID        int64     `json:"id"`
	RuleID    int64     `json:"rule_id"`
	RuleName  string    `json:"rule_name,omitempty"`
	MessageID int64     `json:"message_id"`
	AccountID int64     `json:"account_id"`
	Action    string    `json:"action"`
	Error     string    `json:"error"`
	CreatedAt time.Time `json:"created_at"`
}

// ValidateRule checks a rule definition before storing it.
func ValidateRule(r *Rule) error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		return fmt.Errorf("规则名称不能为空")
	}
	if r.MatchMode != RuleMatchAny {
		r.MatchMode = RuleMatchAll
	}
	if len(r.Conditions) == 0 {
		return fmt.Errorf("规则至少需要一个条件")
	}
	for i := range r.Conditions {
		c := &r.Conditions[i]
		c.Field = strings.TrimSpace(c.Field)
		c.Value = strings.TrimSpace(c.Value)
		switch c.Field {
		case CondFromContains, CondFromEquals, CondSubjectContains, CondBodyContains:
			if c.Value == "" {
				return fmt.Errorf("条件「%s」的值不能为空", c.Field)
			}
		case CondAccountID:
			if id, err := strconv.ParseInt(c.Value, 10, 64); err != nil || id <= 0 {
				return fmt.Errorf("收件账号条件无效: %q", c.Value)
			}
		case CondHasAttachment:
			if c.Value != "0" {
				c.Value = "1"
			}
		default:
			return fmt.Errorf("未知条件字段 %q", c.Field)
		}
	}
	if len(r.Actions) == 0 {
		return fmt.Errorf("规则至少需要一个动作")
	}
	seen := map[string]bool{}
	var actions []RuleAction
	terminals := 0
	for _, a := range r.Actions {
		a.Type = strings.TrimSpace(a.Type)
		a.Folder = strings.TrimSpace(a.Folder)
		switch a.Type {
		case ActionMove:
			if a.Folder == "" {
				return fmt.Errorf("移动动作需要指定目标文件夹")
			}
			terminals++
		case ActionArchive, ActionDelete:
			a.Folder = ""
			terminals++
		case ActionMarkRead, ActionStar, ActionSkipNotify:
			a.Folder = ""
		default:
			return fmt.Errorf("未知动作 %q", a.Type)
		}
		if seen[a.Type] {
			continue // dedupe, keep first
		}
		seen[a.Type] = true
		actions = append(actions, a)
	}
	if terminals > 1 {
		return fmt.Errorf("移动/归档/删除只能选一个")
	}
	r.Actions = actions
	return nil
}

// MatchRule reports whether a message satisfies the rule conditions.
// Matching is case-insensitive substring (from_equals compares the
// sender address, falling back to the full From header).
func MatchRule(r *Rule, m *Message) bool {
	if len(r.Conditions) == 0 {
		return false
	}
	for _, c := range r.Conditions {
		ok := matchCondition(c, m)
		if r.MatchMode == RuleMatchAny {
			if ok {
				return true
			}
		} else if !ok {
			return false
		}
	}
	return r.MatchMode != RuleMatchAny
}

func matchCondition(c RuleCondition, m *Message) bool {
	v := strings.ToLower(c.Value)
	switch c.Field {
	case CondFromContains:
		hay := strings.ToLower(m.From + " " + m.FromName + " " + m.FromEmail)
		return strings.Contains(hay, v)
	case CondFromEquals:
		if m.FromEmail != "" {
			return strings.EqualFold(m.FromEmail, c.Value)
		}
		return strings.EqualFold(strings.TrimSpace(m.From), c.Value)
	case CondSubjectContains:
		return strings.Contains(strings.ToLower(m.Subject), v)
	case CondBodyContains:
		return strings.Contains(strings.ToLower(m.BodyText), v) ||
			strings.Contains(strings.ToLower(m.Snippet), v)
	case CondAccountID:
		id, _ := strconv.ParseInt(c.Value, 10, 64)
		return m.AccountID == id
	case CondHasAttachment:
		return m.HasAttach == (c.Value == "1")
	}
	return false
}

// --- store CRUD ---

func scanRule(row interface{ Scan(...any) error }) (*Rule, error) {
	var r Rule
	var enabled int
	var condJSON, actJSON string
	var lastHit sql.NullInt64
	var created, updated int64
	err := row.Scan(&r.ID, &r.Name, &enabled, &r.SortOrder, &r.MatchMode,
		&condJSON, &actJSON, &r.HitCount, &lastHit, &created, &updated)
	if err != nil {
		return nil, err
	}
	r.Enabled = enabled == 1
	json.Unmarshal([]byte(condJSON), &r.Conditions)
	json.Unmarshal([]byte(actJSON), &r.Actions)
	if r.Conditions == nil {
		r.Conditions = []RuleCondition{}
	}
	if r.Actions == nil {
		r.Actions = []RuleAction{}
	}
	if lastHit.Valid {
		t := time.Unix(lastHit.Int64, 0)
		r.LastHitAt = &t
	}
	r.CreatedAt = time.Unix(created, 0)
	r.UpdatedAt = time.Unix(updated, 0)
	return &r, nil
}

const ruleCols = `id,name,enabled,sort_order,match_mode,conditions,actions,hit_count,last_hit_at,created_at,updated_at`

// ListRules returns all rules in execution order.
func (s *Store) ListRules() ([]*Rule, error) {
	rows, err := s.db.Query(`SELECT ` + ruleCols + ` FROM rules ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Rule
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRule(id int64) (*Rule, error) {
	return scanRule(s.db.QueryRow(`SELECT `+ruleCols+` FROM rules WHERE id=?`, id))
}

// SaveRule inserts (ID=0, appended at the end) or updates a rule.
func (s *Store) SaveRule(r *Rule) (*Rule, error) {
	if err := ValidateRule(r); err != nil {
		return nil, err
	}
	condJSON, _ := json.Marshal(r.Conditions)
	actJSON, _ := json.Marshal(r.Actions)
	now := time.Now().Unix()
	if r.ID == 0 {
		var maxOrder sql.NullInt64
		s.db.QueryRow(`SELECT MAX(sort_order) FROM rules`).Scan(&maxOrder)
		r.SortOrder = int(maxOrder.Int64) + 1
		res, err := s.db.Exec(`INSERT INTO rules(name,enabled,sort_order,match_mode,conditions,actions,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?)`,
			r.Name, b2i(r.Enabled), r.SortOrder, r.MatchMode, condJSON, actJSON, now, now)
		if err != nil {
			return nil, err
		}
		r.ID, _ = res.LastInsertId()
	} else {
		res, err := s.db.Exec(`UPDATE rules SET name=?,enabled=?,match_mode=?,conditions=?,actions=?,updated_at=? WHERE id=?`,
			r.Name, b2i(r.Enabled), r.MatchMode, condJSON, actJSON, now, r.ID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("规则不存在")
		}
	}
	return s.GetRule(r.ID)
}

func (s *Store) DeleteRule(id int64) error {
	res, err := s.db.Exec(`DELETE FROM rules WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("规则不存在")
	}
	return nil
}

func (s *Store) SetRuleEnabled(id int64, enabled bool) error {
	_, err := s.db.Exec(`UPDATE rules SET enabled=?, updated_at=? WHERE id=?`,
		b2i(enabled), time.Now().Unix(), id)
	return err
}

// MoveRule swaps a rule with its neighbour (dir -1 up, +1 down).
func (s *Store) MoveRule(id int64, dir int) error {
	rules, err := s.ListRules()
	if err != nil {
		return err
	}
	for i, r := range rules {
		if r.ID != id {
			continue
		}
		j := i + dir
		if j < 0 || j >= len(rules) {
			return nil
		}
		// Normalize to dense order, then swap positions.
		rules[i], rules[j] = rules[j], rules[i]
		for k, rr := range rules {
			if _, err := s.db.Exec(`UPDATE rules SET sort_order=? WHERE id=?`, k+1, rr.ID); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("规则不存在")
}

func (s *Store) recordRuleHit(ruleID int64, count int) {
	s.db.Exec(`UPDATE rules SET hit_count=hit_count+?, last_hit_at=? WHERE id=?`,
		count, time.Now().Unix(), ruleID)
}

func (s *Store) recordRuleFailure(rule *Rule, m *Message, action string, err error) {
	log.Printf("rule %q action %s on message %d failed: %v", rule.Name, action, m.ID, err)
	s.db.Exec(`INSERT INTO rule_logs(rule_id,message_id,account_id,action,error,created_at)
		VALUES(?,?,?,?,?,?)`, rule.ID, m.ID, m.AccountID, action, err.Error(), time.Now().Unix())
	// Keep the log bounded.
	s.db.Exec(`DELETE FROM rule_logs WHERE id NOT IN (SELECT id FROM rule_logs ORDER BY id DESC LIMIT 500)`)
}

// ListRuleLogs returns recent rule execution failures, newest first.
func (s *Store) ListRuleLogs(limit int) ([]*RuleLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT l.id,l.rule_id,COALESCE(r.name,''),l.message_id,l.account_id,l.action,l.error,l.created_at
		FROM rule_logs l LEFT JOIN rules r ON r.id=l.rule_id ORDER BY l.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*RuleLog
	for rows.Next() {
		var l RuleLog
		var created int64
		if err := rows.Scan(&l.ID, &l.RuleID, &l.RuleName, &l.MessageID, &l.AccountID, &l.Action, &l.Error, &created); err != nil {
			return nil, err
		}
		l.CreatedAt = time.Unix(created, 0)
		out = append(out, &l)
	}
	return out, rows.Err()
}

// --- templates ---

// RuleTemplate is a one-click starter rule (editable after adding).
type RuleTemplate struct {
	Key  string
	Name string
	Desc string
	Rule Rule
}

// RuleTemplates are the built-in starter rules.
func RuleTemplates() []RuleTemplate {
	return []RuleTemplate{
		{
			Key: "verify-code", Name: "验证码邮件", Desc: "主题或正文含「验证码 / verification code」→ 星标，方便快速找到",
			Rule: Rule{Name: "验证码邮件", Enabled: true, MatchMode: RuleMatchAny,
				Conditions: []RuleCondition{
					{CondSubjectContains, "验证码"},
					{CondBodyContains, "验证码"},
					{CondSubjectContains, "verification code"},
				},
				Actions: []RuleAction{{Type: ActionStar}}},
		},
		{
			Key: "bill-invoice", Name: "账单与发票", Desc: "主题含「账单 / 发票 / invoice」→ 星标",
			Rule: Rule{Name: "账单与发票", Enabled: true, MatchMode: RuleMatchAny,
				Conditions: []RuleCondition{
					{CondSubjectContains, "账单"},
					{CondSubjectContains, "发票"},
					{CondSubjectContains, "invoice"},
				},
				Actions: []RuleAction{{Type: ActionStar}}},
		},
		{
			Key: "promo", Name: "推广邮件", Desc: "主题含「推广 / 优惠 / 促销」→ 标已读并跳过提醒（不删除，可再编辑）",
			Rule: Rule{Name: "推广邮件", Enabled: true, MatchMode: RuleMatchAny,
				Conditions: []RuleCondition{
					{CondSubjectContains, "推广"},
					{CondSubjectContains, "优惠"},
					{CondSubjectContains, "促销"},
				},
				Actions: []RuleAction{{Type: ActionMarkRead}, {Type: ActionSkipNotify}}},
		},
	}
}

// AddRuleTemplate creates a rule from a template key.
func (s *Store) AddRuleTemplate(key string) (*Rule, error) {
	for _, t := range RuleTemplates() {
		if t.Key != key {
			continue
		}
		existing, err := s.ListRules()
		if err != nil {
			return nil, err
		}
		for _, r := range existing {
			if r.Name == t.Rule.Name {
				return nil, fmt.Errorf("已存在同名规则「%s」，可直接编辑它", t.Rule.Name)
			}
		}
		rule := t.Rule
		return s.SaveRule(&rule)
	}
	return nil, fmt.Errorf("未知规则模板 %q", key)
}

// --- execution ---

// ruleRunResult tracks per-message outcomes during one execution pass.
type ruleRunResult struct {
	skipNotify map[int64]bool
	terminal   map[int64]bool // moved/archived/deleted: no further rules
	matched    int
	failed     int
}

// ApplyRulesToNewMail runs enabled rules over genuinely new INBOX
// messages (called after sync stores them, before notification).
// Returns the subset that should still trigger a notification
// (skip_notify removed) with Seen/Flagged/Folder refreshed.
// Failures are logged, never returned: sync must not break.
func (s *Service) ApplyRulesToNewMail(acct *Account, msgs []*Message) []*Message {
	if len(msgs) == 0 {
		return msgs
	}
	rules, err := s.Store.ListRules()
	if err != nil || len(rules) == 0 {
		return msgs
	}
	res := s.runRules(rules, msgs)
	var notify []*Message
	for _, m := range msgs {
		if res.skipNotify[m.ID] {
			continue
		}
		// Refresh flags for the event payload; row may be gone after
		// a move without COPYUID — keep the in-memory copy then.
		if fresh, err := s.Store.GetMessage(m.ID); err == nil {
			*m = *fresh
		}
		notify = append(notify, m)
	}
	return notify
}

// runRules applies rules (in order) to messages. Disabled rules are
// skipped; a message hit by a terminal action leaves the pool.
func (s *Service) runRules(rules []*Rule, msgs []*Message) *ruleRunResult {
	res := &ruleRunResult{skipNotify: map[int64]bool{}, terminal: map[int64]bool{}}
	pool := msgs
	for _, rule := range rules {
		if !rule.Enabled || len(pool) == 0 {
			continue
		}
		var matched []*Message
		for _, m := range pool {
			if MatchRule(rule, m) {
				matched = append(matched, m)
			}
		}
		if len(matched) == 0 {
			continue
		}
		res.matched += len(matched)
		s.Store.recordRuleHit(rule.ID, len(matched))
		s.applyRuleActions(rule, matched, res)
		if len(res.terminal) > 0 {
			var rest []*Message
			for _, m := range pool {
				if !res.terminal[m.ID] {
					rest = append(rest, m)
				}
			}
			pool = rest
		}
	}
	return res
}

// applyRuleActions executes one rule's actions over its matched
// messages, grouped per action so each action is one batch (one
// connection per account) instead of one connection per message.
func (s *Service) applyRuleActions(rule *Rule, matched []*Message, res *ruleRunResult) {
	ids := make([]int64, len(matched))
	byID := map[int64]*Message{}
	for i, m := range matched {
		ids[i] = m.ID
		byID[m.ID] = m
	}
	// Fixed order: skip_notify, mark_read, star, terminal.
	order := []string{ActionSkipNotify, ActionMarkRead, ActionStar, ActionMove, ActionArchive, ActionDelete}
	byType := map[string]RuleAction{}
	for _, a := range rule.Actions {
		byType[a.Type] = a
	}
	for _, typ := range order {
		a, ok := byType[typ]
		if !ok {
			continue
		}
		switch typ {
		case ActionSkipNotify:
			for _, m := range matched {
				res.skipNotify[m.ID] = true
			}
		case ActionMarkRead, ActionStar, ActionMove, ActionArchive, ActionDelete:
			batchAction := map[string]string{
				ActionMarkRead: BatchRead,
				ActionStar:     BatchStar,
				ActionMove:     BatchMove,
				ActionArchive:  BatchArchive,
				ActionDelete:   BatchDelete,
			}[typ]
			br := s.BatchOrganize(ids, batchAction, a.Folder)
			for id, errStr := range br.Errors {
				res.failed++
				if m := byID[id]; m != nil {
					s.Store.recordRuleFailure(rule, m, typ, fmt.Errorf("%s", errStr))
				}
			}
			if typ == ActionMove || typ == ActionArchive || typ == ActionDelete {
				for _, m := range matched {
					if _, failed := br.Errors[m.ID]; !failed {
						res.terminal[m.ID] = true
					}
				}
			}
		}
	}
}

// RuleApplyReport summarizes a manual run over existing mail.
type RuleApplyReport struct {
	RuleID  int64  `json:"rule_id"`
	Scanned int    `json:"scanned"`
	Matched int    `json:"matched"`
	Failed  int    `json:"failed"`
	Scope   string `json:"scope"`
}

// ManualRuleScopeLimit caps the manual retroactive run.
const ManualRuleScopeLimit = 1000

// ApplyRuleToExisting manually runs one rule over existing INBOX
// mail: the most recent ManualRuleScopeLimit messages (all
// accounts, or the account named by an account_id condition).
// This is the only retroactive path; automatic runs never touch
// history. The rule runs even when disabled (explicit user action).
func (s *Service) ApplyRuleToExisting(ruleID int64) (*RuleApplyReport, error) {
	rule, err := s.Store.GetRule(ruleID)
	if err != nil {
		return nil, fmt.Errorf("规则不存在")
	}
	var accountID int64
	for _, c := range rule.Conditions {
		if c.Field == CondAccountID {
			accountID, _ = strconv.ParseInt(c.Value, 10, 64)
		}
	}
	msgs, err := s.Store.InboxMessagesForRules(accountID, ManualRuleScopeLimit)
	if err != nil {
		return nil, err
	}
	scope := fmt.Sprintf("全部账号收件箱最近 %d 封", ManualRuleScopeLimit)
	if accountID > 0 {
		if acct, err := s.Store.GetAccount(accountID); err == nil {
			scope = fmt.Sprintf("账号 %s 收件箱最近 %d 封", acct.Email, ManualRuleScopeLimit)
		}
	}
	enabled := *rule
	enabled.Enabled = true
	res := s.runRules([]*Rule{&enabled}, msgs)
	return &RuleApplyReport{
		RuleID: ruleID, Scanned: len(msgs), Matched: res.matched,
		Failed: res.failed, Scope: scope,
	}, nil
}

// InboxMessagesForRules loads INBOX messages with bodies for rule
// matching (manual retroactive run), newest first.
func (s *Store) InboxMessagesForRules(accountID int64, limit int) ([]*Message, error) {
	if limit <= 0 {
		limit = ManualRuleScopeLimit
	}
	q := `SELECT m.id,m.account_id,a.email,m.folder,m.uid,m.subject,m.from_addr,m.from_name,m.from_email,m.to_addr,m.date,m.snippet,m.body_text,m.seen,m.flagged,m.has_attach
		FROM messages m JOIN accounts a ON a.id=m.account_id
		WHERE m.folder='INBOX' AND m.deleted=0`
	var args []any
	if accountID > 0 {
		q += ` AND m.account_id=?`
		args = append(args, accountID)
	}
	q += ` ORDER BY m.date DESC, m.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Message
	for rows.Next() {
		var m Message
		var date int64
		var seen, flagged, attach int
		if err := rows.Scan(&m.ID, &m.AccountID, &m.AccountMail, &m.Folder, &m.UID,
			&m.Subject, &m.From, &m.FromName, &m.FromEmail, &m.To, &date,
			&m.Snippet, &m.BodyText, &seen, &flagged, &attach); err != nil {
			return nil, err
		}
		m.Date = time.Unix(date, 0)
		m.Seen, m.Flagged, m.HasAttach = seen == 1, flagged == 1, attach == 1
		out = append(out, &m)
	}
	return out, rows.Err()
}
