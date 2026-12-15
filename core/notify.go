package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// New-mail event interface (v0.6). Core emits a NewMailEvent whenever
// a sync brings genuinely new INBOX mail; consumers are the webhook
// dispatcher below, the web UI's SSE badge refresh, and any future
// platform shell (desktop/mobile notifications in packaging layers).
// Core itself knows nothing about phones or network topology.

// NewMailMessage is one new message in an event (no body, just the
// fields a notification needs).
type NewMailMessage struct {
	ID        int64     `json:"id"`
	Folder    string    `json:"folder"`
	From      string    `json:"from"`
	FromName  string    `json:"from_name,omitempty"`
	FromEmail string    `json:"from_email,omitempty"`
	Subject   string    `json:"subject"`
	Snippet   string    `json:"snippet,omitempty"`
	Date      time.Time `json:"date"`
	Seen      bool      `json:"seen"`
}

// NewMailEvent is emitted once per sync that found new INBOX mail.
// Messages is capped (see maxEventMessages); Count is the true total.
type NewMailEvent struct {
	Type         string           `json:"event"` // "new_mail" | "test"
	AccountID    int64            `json:"account_id"`
	AccountEmail string           `json:"account_email"`
	Protocol     string           `json:"protocol"`
	Count        int              `json:"count"`
	Messages     []NewMailMessage `json:"messages"`
	At           time.Time        `json:"received_at"`
}

const maxEventMessages = 20

// SubscribeNewMail registers a listener for new-mail events and
// returns an unsubscribe function. Listeners run on their own
// goroutine and must not block for long.
func (s *Service) SubscribeNewMail(fn func(*NewMailEvent)) func() {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	if s.listeners == nil {
		s.listeners = map[int]func(*NewMailEvent){}
	}
	id := s.nextListener
	s.nextListener++
	s.listeners[id] = fn
	return func() {
		s.notifyMu.Lock()
		delete(s.listeners, id)
		s.notifyMu.Unlock()
	}
}

// emitNewMail records last-new-mail time and fans the event out to
// the legacy hook, the typed hook, subscribers, and the webhook.
// Initial history imports are suppressed by the caller (see
// syncAccount), so listeners only see mail that arrived after setup.
func (s *Service) emitNewMail(acct *Account, msgs []*Message) {
	if len(msgs) == 0 {
		return
	}
	now := time.Now()
	s.Store.TouchLastNewMail(acct.ID, now)
	s.setLastNewMail(acct.ID, now)
	ev := &NewMailEvent{
		Type: "new_mail", AccountID: acct.ID, AccountEmail: acct.Email,
		Protocol: acct.Protocol, Count: len(msgs), At: now,
	}
	for _, m := range msgs {
		if len(ev.Messages) >= maxEventMessages {
			break
		}
		ev.Messages = append(ev.Messages, NewMailMessage{
			ID: m.ID, Folder: m.Folder, From: m.From, FromName: m.FromName,
			FromEmail: m.FromEmail, Subject: m.Subject, Snippet: m.Snippet,
			Date: m.Date, Seen: m.Seen,
		})
	}
	if s.OnNewMail != nil {
		go s.OnNewMail(acct, len(msgs))
	}
	if s.OnNewMailEvent != nil {
		go s.OnNewMailEvent(ev)
	}
	s.notifyMu.Lock()
	fns := make([]func(*NewMailEvent), 0, len(s.listeners))
	for _, fn := range s.listeners {
		fns = append(fns, fn)
	}
	s.notifyMu.Unlock()
	for _, fn := range fns {
		go fn(ev)
	}
	// Webhook delivery is core-side so every shell form gets it;
	// configuration lives in settings (设置中心 → 提醒).
	if cfg := LoadNotifyConfig(s.Store); cfg.Enabled && cfg.URL != "" {
		go s.deliverWebhook(cfg, ev)
	}
}

// --- webhook configuration ---

// NotifyConfig is the webhook + basic filter configuration.
type NotifyConfig struct {
	Enabled  bool
	URL      string
	Headers  string   // raw "Key: Value" lines, as typed in settings
	Keywords []string // any keyword must match subject/snippet/from
	Senders  []string // whitelist: from must contain one entry
}

const (
	settingWebhookEnabled  = "notify_webhook_enabled"
	settingWebhookURL      = "notify_webhook_url"
	settingWebhookHeaders  = "notify_webhook_headers"
	settingNotifyKeywords  = "notify_keywords"
	settingNotifySenders   = "notify_senders"
	settingNotifyLastState = "notify_last_status"
	settingNotifyLastAt    = "notify_last_at"
)

func splitList(s string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '，' || r == '\n' || r == ';' || r == '；'
	}) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// LoadNotifyConfig reads the webhook configuration from settings.
func LoadNotifyConfig(st *Store) NotifyConfig {
	return NotifyConfig{
		Enabled:  st.GetSettingDefault(settingWebhookEnabled, "0") == "1",
		URL:      strings.TrimSpace(st.GetSettingDefault(settingWebhookURL, "")),
		Headers:  st.GetSettingDefault(settingWebhookHeaders, ""),
		Keywords: splitList(st.GetSettingDefault(settingNotifyKeywords, "")),
		Senders:  splitList(st.GetSettingDefault(settingNotifySenders, "")),
	}
}

// SaveNotifyConfig validates and stores the webhook configuration.
func SaveNotifyConfig(st *Store, cfg NotifyConfig) error {
	cfg.URL = strings.TrimSpace(cfg.URL)
	if cfg.URL != "" {
		u, err := url.Parse(cfg.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("Webhook URL 无效（须为 http:// 或 https:// 地址）")
		}
	}
	if _, err := parseWebhookHeaders(cfg.Headers); err != nil {
		return err
	}
	enabled := "0"
	if cfg.Enabled {
		enabled = "1"
	}
	st.SetSetting(settingWebhookEnabled, enabled)
	st.SetSetting(settingWebhookURL, cfg.URL)
	st.SetSetting(settingWebhookHeaders, cfg.Headers)
	st.SetSetting(settingNotifyKeywords, strings.Join(cfg.Keywords, ", "))
	st.SetSetting(settingNotifySenders, strings.Join(cfg.Senders, ", "))
	return nil
}

// parseWebhookHeaders parses "Key: Value" lines (blank/# lines skipped).
func parseWebhookHeaders(raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		k = strings.TrimSpace(k)
		if !ok || k == "" || strings.ContainsAny(k, " \t") {
			return nil, fmt.Errorf("自定义请求头格式无效：%q（应为「名称: 值」每行一条）", line)
		}
		out[k] = strings.TrimSpace(v)
	}
	return out, nil
}

// matchNotifyFilter applies the keyword/sender filter to one message.
// Both lists empty = everything passes; when both are set, both must
// pass (sender whitelist AND keyword).
func matchNotifyFilter(cfg NotifyConfig, m NewMailMessage) bool {
	if len(cfg.Senders) > 0 {
		hay := strings.ToLower(m.From + " " + m.FromEmail + " " + m.FromName)
		ok := false
		for _, sender := range cfg.Senders {
			if strings.Contains(hay, strings.ToLower(sender)) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if len(cfg.Keywords) > 0 {
		hay := strings.ToLower(m.Subject + " " + m.Snippet + " " + m.From)
		ok := false
		for _, kw := range cfg.Keywords {
			if strings.Contains(hay, strings.ToLower(kw)) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// filterEvent returns a copy of the event with only matching
// messages, or nil when nothing matches (no webhook sent).
func filterEvent(cfg NotifyConfig, ev *NewMailEvent) *NewMailEvent {
	if len(cfg.Keywords) == 0 && len(cfg.Senders) == 0 {
		return ev
	}
	out := *ev
	out.Messages = nil
	for _, m := range ev.Messages {
		if matchNotifyFilter(cfg, m) {
			out.Messages = append(out.Messages, m)
		}
	}
	if len(out.Messages) == 0 {
		return nil
	}
	out.Count = len(out.Messages)
	return &out
}

// webhookPayload is the JSON body POSTed to the configured URL.
func webhookPayload(ev *NewMailEvent) map[string]any {
	return map[string]any{
		"event":       ev.Type,
		"account":     map[string]any{"id": ev.AccountID, "email": ev.AccountEmail, "protocol": ev.Protocol},
		"count":       ev.Count,
		"messages":    ev.Messages,
		"received_at": ev.At.Format(time.RFC3339),
	}
}

var (
	webhookClient       = &http.Client{Timeout: 10 * time.Second}
	webhookRetryBackoff = []time.Duration{time.Second, 3 * time.Second, 9 * time.Second}
)

// postWebhook makes one delivery attempt; returns HTTP status.
func postWebhook(cfg NotifyConfig, ev *NewMailEvent) (int, error) {
	body, err := json.Marshal(webhookPayload(ev))
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequest(http.MethodPost, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "YouShu/"+Version)
	req.Header.Set("X-YouShu-Event", ev.Type)
	headers, err := parseWebhookHeaders(cfg.Headers)
	if err != nil {
		return 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := webhookClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}

// deliverWebhook filters, then POSTs with limited retries
// (1 initial + len(webhookRetryBackoff) retries, 2xx = success).
// The outcome is recorded in settings for the 提醒 settings page.
func (s *Service) deliverWebhook(cfg NotifyConfig, ev *NewMailEvent) {
	filtered := filterEvent(cfg, ev)
	if filtered == nil {
		return
	}
	var lastErr error
	var status int
	for attempt := 0; ; attempt++ {
		status, lastErr = postWebhook(cfg, filtered)
		if lastErr == nil && status >= 200 && status < 300 {
			s.recordWebhookResult(fmt.Sprintf("成功（HTTP %d，%d 封）", status, filtered.Count))
			return
		}
		if attempt >= len(webhookRetryBackoff) {
			break
		}
		time.Sleep(webhookRetryBackoff[attempt])
	}
	if lastErr != nil {
		log.Printf("webhook delivery failed: %v", lastErr)
		s.recordWebhookResult("失败：" + lastErr.Error())
	} else {
		log.Printf("webhook delivery failed: HTTP %d", status)
		s.recordWebhookResult(fmt.Sprintf("失败：HTTP %d（已重试 %d 次）", status, len(webhookRetryBackoff)))
	}
}

func (s *Service) recordWebhookResult(state string) {
	s.Store.SetSetting(settingNotifyLastState, state)
	s.Store.SetSetting(settingNotifyLastAt, strconv.FormatInt(time.Now().Unix(), 10))
}

// WebhookLastResult returns the last delivery outcome for display.
func WebhookLastResult(st *Store) (state string, at *time.Time) {
	state = st.GetSettingDefault(settingNotifyLastState, "")
	if v := st.GetSettingDefault(settingNotifyLastAt, ""); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			t := time.Unix(n, 0)
			at = &t
		}
	}
	return state, at
}

// SendTestWebhook posts a synthetic test event once (no retries, no
// filter) so the settings page can verify URL/headers immediately.
func (s *Service) SendTestWebhook(cfg NotifyConfig) error {
	if strings.TrimSpace(cfg.URL) == "" {
		return fmt.Errorf("先填写 Webhook URL")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("Webhook URL 无效（须为 http:// 或 https:// 地址）")
	}
	ev := &NewMailEvent{
		Type: "test", AccountEmail: "test@youshu.local", Protocol: ProtocolIMAP,
		Count: 1, At: time.Now(),
		Messages: []NewMailMessage{{
			Folder: "INBOX", From: "YouShu <test@youshu.local>",
			FromName: "YouShu", FromEmail: "test@youshu.local",
			Subject: "邮枢 Webhook 测试", Snippet: "这是一条测试通知，收到说明配置可用。",
			Date: time.Now(),
		}},
	}
	status, err := postWebhook(cfg, ev)
	if err != nil {
		s.recordWebhookResult("测试失败：" + err.Error())
		return err
	}
	if status < 200 || status >= 300 {
		s.recordWebhookResult(fmt.Sprintf("测试失败：HTTP %d", status))
		return fmt.Errorf("对方返回 HTTP %d", status)
	}
	s.recordWebhookResult(fmt.Sprintf("测试成功（HTTP %d）", status))
	return nil
}
