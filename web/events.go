package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/youshu/youshu/core"
)

// events is the SSE endpoint feeding live unread-badge refresh in
// the nav. It sends the current counts on connect, then a counts
// update on every core new-mail event, with heartbeat comments so
// proxies/browsers keep the connection. Lightweight by design:
// no message bodies, just badge numbers.
func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	send := func(payload map[string]any) bool {
		b, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: counts\ndata: %s\n\n", b); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	countsPayload := func(ev *core.NewMailEvent) map[string]any {
		_, unread, _, _, _ := h.svc.Store.MessageCounts(0)
		acctUnread, _ := h.svc.Store.AccountUnreadCounts()
		accounts := map[string]int{}
		for id, n := range acctUnread {
			accounts[fmt.Sprint(id)] = n
		}
		p := map[string]any{"unread": unread, "accounts": accounts}
		if ev != nil {
			p["new_mail"] = map[string]any{
				"account_id": ev.AccountID, "account_email": ev.AccountEmail,
				"count": ev.Count,
			}
		}
		return p
	}

	if !send(countsPayload(nil)) {
		return
	}
	ch := make(chan *core.NewMailEvent, 8)
	unsubscribe := h.svc.SubscribeNewMail(func(ev *core.NewMailEvent) {
		select {
		case ch <- ev:
		default: // slow client: badge refresh is best-effort
		}
	})
	defer unsubscribe()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			if !send(countsPayload(ev)) {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
