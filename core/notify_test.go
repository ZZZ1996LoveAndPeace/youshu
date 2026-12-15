package core

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type webhookCapture struct {
	mu       sync.Mutex
	requests []map[string]any
	headers  []http.Header
	failNext int
}

func (wc *webhookCapture) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var payload map[string]any
	json.Unmarshal(body, &payload)
	wc.mu.Lock()
	wc.requests = append(wc.requests, payload)
	wc.headers = append(wc.headers, r.Header.Clone())
	fail := wc.failNext > 0
	if fail {
		wc.failNext--
	}
	wc.mu.Unlock()
	if fail {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (wc *webhookCapture) count() int {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	return len(wc.requests)
}

func testEvent() *NewMailEvent {
	return &NewMailEvent{
		Type: "new_mail", AccountID: 1, AccountEmail: "me@qq.com",
		Protocol: ProtocolIMAP, Count: 2, At: time.Now(),
		Messages: []NewMailMessage{
			{ID: 11, Folder: "INBOX", From: "Bank <alert@bank.com>", FromName: "Bank",
				FromEmail: "alert@bank.com", Subject: "账单提醒", Snippet: "本月账单已出", Date: time.Now()},
			{ID: 12, Folder: "INBOX", From: "News <news@site.com>", FromName: "News",
				FromEmail: "news@site.com", Subject: "每周资讯", Snippet: "本周热点", Date: time.Now()},
		},
	}
}

func TestWebhookDeliveryAndHeaders(t *testing.T) {
	svc, _, _ := setupOrganize(t, true)
	wc := &webhookCapture{}
	srv := httptest.NewServer(http.HandlerFunc(wc.handler))
	defer srv.Close()
	cfg := NotifyConfig{
		Enabled: true, URL: srv.URL,
		Headers: "Authorization: Bearer test-token\nX-Custom: youshu",
	}
	if err := SaveNotifyConfig(svc.Store, cfg); err != nil {
		t.Fatal(err)
	}
	loaded := LoadNotifyConfig(svc.Store)
	if !loaded.Enabled || loaded.URL != srv.URL {
		t.Fatalf("config round-trip %+v", loaded)
	}
	svc.deliverWebhook(loaded, testEvent())
	if wc.count() != 1 {
		t.Fatalf("requests=%d want 1", wc.count())
	}
	payload := wc.requests[0]
	if payload["event"] != "new_mail" {
		t.Errorf("payload event=%v", payload["event"])
	}
	acct, _ := payload["account"].(map[string]any)
	if acct["email"] != "me@qq.com" || acct["protocol"] != "imap" {
		t.Errorf("payload account=%v", acct)
	}
	msgs, _ := payload["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("payload messages=%v", payload["messages"])
	}
	first, _ := msgs[0].(map[string]any)
	if first["subject"] != "账单提醒" || first["from_email"] != "alert@bank.com" || first["snippet"] == "" {
		t.Errorf("payload message=%v", first)
	}
	hdr := wc.headers[0]
	if hdr.Get("Authorization") != "Bearer test-token" || hdr.Get("X-Custom") != "youshu" {
		t.Errorf("custom headers missing: %v", hdr)
	}
	if hdr.Get("X-YouShu-Event") != "new_mail" {
		t.Errorf("event header=%q", hdr.Get("X-YouShu-Event"))
	}
	if state, at := WebhookLastResult(svc.Store); !strings.Contains(state, "成功") || at == nil {
		t.Errorf("last result %q %v", state, at)
	}
}

func TestWebhookFilter(t *testing.T) {
	svc, _, _ := setupOrganize(t, true)
	wc := &webhookCapture{}
	srv := httptest.NewServer(http.HandlerFunc(wc.handler))
	defer srv.Close()

	// Keyword filter keeps only the billing mail.
	cfg := NotifyConfig{Enabled: true, URL: srv.URL, Keywords: []string{"账单"}}
	svc.deliverWebhook(cfg, testEvent())
	if wc.count() != 1 {
		t.Fatalf("requests=%d want 1", wc.count())
	}
	msgs, _ := wc.requests[0]["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("filtered messages=%d want 1", len(msgs))
	}
	// Sender whitelist + keyword both must pass.
	cfg = NotifyConfig{Enabled: true, URL: srv.URL,
		Senders: []string{"bank.com"}, Keywords: []string{"不存在的词"}}
	svc.deliverWebhook(cfg, testEvent())
	if wc.count() != 1 {
		t.Errorf("non-matching event delivered, requests=%d", wc.count())
	}
	// Sender whitelist alone.
	cfg = NotifyConfig{Enabled: true, URL: srv.URL, Senders: []string{"news@site.com"}}
	svc.deliverWebhook(cfg, testEvent())
	if wc.count() != 2 {
		t.Fatalf("requests=%d want 2", wc.count())
	}
	msgs, _ = wc.requests[1]["messages"].([]any)
	if len(msgs) != 1 {
		t.Errorf("whitelist messages=%d want 1", len(msgs))
	}
}

func TestWebhookRetryAndTest(t *testing.T) {
	old := webhookRetryBackoff
	webhookRetryBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { webhookRetryBackoff = old }()

	svc, _, _ := setupOrganize(t, true)
	wc := &webhookCapture{failNext: 2}
	srv := httptest.NewServer(http.HandlerFunc(wc.handler))
	defer srv.Close()
	cfg := NotifyConfig{Enabled: true, URL: srv.URL}
	svc.deliverWebhook(cfg, testEvent())
	if wc.count() != 3 {
		t.Fatalf("attempts=%d want 3 (2 failures + success)", wc.count())
	}
	if state, _ := WebhookLastResult(svc.Store); !strings.Contains(state, "成功") {
		t.Errorf("last result %q", state)
	}
	// Test button path.
	if err := svc.SendTestWebhook(cfg); err != nil {
		t.Fatal(err)
	}
	if wc.requests[wc.count()-1]["event"] != "test" {
		t.Errorf("test payload event=%v", wc.requests[wc.count()-1]["event"])
	}
	// Validation.
	if err := SaveNotifyConfig(svc.Store, NotifyConfig{URL: "ftp://x"}); err == nil {
		t.Error("invalid URL accepted")
	}
	if err := SaveNotifyConfig(svc.Store, NotifyConfig{URL: srv.URL, Headers: "bad header line"}); err == nil {
		t.Error("invalid header accepted")
	}
	if err := svc.SendTestWebhook(NotifyConfig{}); err == nil {
		t.Error("empty URL test accepted")
	}
}
