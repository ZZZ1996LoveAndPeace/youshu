// Package web is the server-rendered UI for YouShu.
package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/youshu/youshu/core"
)

type Handler struct {
	svc      *core.Service
	mu       sync.Mutex
	sessions map[string]bool
}

func NewHandler(svc *core.Service) *Handler {
	return &Handler{svc: svc, sessions: map[string]bool{}}
}

// adminPasswordHash returns the configured UI password hash, from
// YOUSHU_ADMIN_PASSWORD / YOUSHU_ADMIN_PASSWORD_FILE env or first-run setup.
func (h *Handler) adminPasswordHash() (string, bool) {
	if pw := os.Getenv("YOUSHU_ADMIN_PASSWORD"); pw != "" {
		return hashPW(pw), true
	}
	if f := os.Getenv("YOUSHU_ADMIN_PASSWORD_FILE"); f != "" {
		if b, err := os.ReadFile(f); err == nil && strings.TrimSpace(string(b)) != "" {
			return hashPW(strings.TrimSpace(string(b))), true
		}
	}
	return h.svc.Store.GetSetting("admin_password_hash")
}

func hashPW(pw string) string {
	h := sha256.Sum256([]byte("youshu:" + pw))
	return hex.EncodeToString(h[:])
}

func (h *Handler) authed(r *http.Request) bool {
	c, err := r.Cookie("youshu_session")
	if err != nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[c.Value]
}

func (h *Handler) newSession(w http.ResponseWriter) {
	b := make([]byte, 24)
	rand.Read(b)
	token := hex.EncodeToString(b)
	h.mu.Lock()
	h.sessions[token] = true
	h.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "youshu_session", Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("/", h.guard(h.inbox))
	mux.HandleFunc("/message", h.guard(h.inbox))
	mux.HandleFunc("/mark", h.guard(h.mark))
	// Compose / drafts / sent.
	mux.HandleFunc("/compose", h.guard(h.composePage))
	mux.HandleFunc("/compose/save", h.guard(h.composeSave))
	mux.HandleFunc("/compose/send", h.guard(h.composeSend))
	mux.HandleFunc("/drafts", h.guard(h.draftsPage))
	mux.HandleFunc("/drafts/delete", h.guard(h.draftDelete))
	mux.HandleFunc("/sent", h.guard(h.sentPage))
	// Settings center.
	mux.HandleFunc("/settings", h.guard(h.settingsAppearance))
	mux.HandleFunc("/settings/appearance", h.guard(h.saveAppearance))
	mux.HandleFunc("/settings/accounts", h.guard(h.settingsAccounts))
	mux.HandleFunc("/settings/accounts/edit", h.guard(h.accountFormPage))
	mux.HandleFunc("/settings/accounts/save", h.guard(h.saveAccount))
	mux.HandleFunc("/settings/accounts/diagnose", h.guard(h.diagnoseAccount))
	mux.HandleFunc("/settings/accounts/signature", h.guard(h.saveSignature))
	mux.HandleFunc("/settings/accounts/delete", h.guard(h.deleteAccount))
	mux.HandleFunc("/settings/accounts/sync", h.guard(h.syncAccount))
	mux.HandleFunc("/settings/mcp", h.guard(h.settingsMCP))
	mux.HandleFunc("/settings/mcp/enabled", h.guard(h.saveMCPEnabled))
	mux.HandleFunc("/settings/token", h.guard(h.createToken))
	mux.HandleFunc("/settings/token/delete", h.guard(h.deleteToken))
	mux.HandleFunc("/settings/system", h.guard(h.settingsSystem))
	mux.HandleFunc("/settings/system/sync-all", h.guard(h.syncAll))
	// Legacy paths (v0.2 bookmarks).
	mux.HandleFunc("/accounts", h.guard(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/settings/accounts", http.StatusSeeOther)
	}))
	mux.HandleFunc("/login", h.login)
	mux.HandleFunc("/setup", h.setup)
	mux.HandleFunc("/logout", h.logout)
}

// render injects appearance prefs into every page.
func (h *Handler) render(w http.ResponseWriter, name string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	if _, ok := data["Prefs"]; !ok {
		data["Prefs"] = h.loadPrefs()
	}
	render(w, name, data)
}

func (h *Handler) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := h.adminPasswordHash(); !ok {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		if !h.authed(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (h *Handler) setup(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminPasswordHash(); ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodPost {
		pw := r.FormValue("password")
		if len(pw) < 6 {
			h.render(w, "setup", map[string]any{"Error": "口令至少 6 位"})
			return
		}
		h.svc.Store.SetSetting("admin_password_hash", hashPW(pw))
		h.newSession(w)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	h.render(w, "setup", nil)
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		want, _ := h.adminPasswordHash()
		got := hashPW(r.FormValue("password"))
		if subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1 {
			h.newSession(w)
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		h.render(w, "login", map[string]any{"Error": "口令错误"})
		return
	}
	h.render(w, "login", nil)
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("youshu_session"); err == nil {
		h.mu.Lock()
		delete(h.sessions, c.Value)
		h.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "youshu_session", Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

type counts struct{ Total, Unread, Flagged, Attach int }

// navData builds the shared left-nav data (accounts + unread badges).
func (h *Handler) navData() map[string]any {
	accounts, _ := h.svc.Store.ListAccounts()
	acctUnread, _ := h.svc.Store.AccountUnreadCounts()
	total, unread, flagged, attach, _ := h.svc.Store.MessageCounts(0)
	draftCount, _ := h.svc.Store.DraftCount()
	return map[string]any{
		"Accounts": accounts, "AcctUnread": acctUnread,
		"Counts":     counts{total, unread, flagged, attach},
		"DraftCount": draftCount,
		"View":       "all", "AccountID": int64(0), "Page": "",
	}
}

func (h *Handler) inbox(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/message" {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	accountID, _ := strconv.ParseInt(q.Get("account"), 10, 64)
	view := q.Get("view")
	if q.Get("unseen") == "1" { // v0.1 link compat
		view = "unseen"
	}
	switch view {
	case "unseen", "flagged", "attach":
	default:
		view = "all"
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize := h.loadPrefs().PageSize
	msgs, err := h.svc.Store.ListMessages(core.ListOptions{
		AccountID:   accountID,
		UnseenOnly:  view == "unseen",
		FlaggedOnly: view == "flagged",
		AttachOnly:  view == "attach",
		Query:       q.Get("q"),
		Limit:       pageSize + 1,
		Offset:      (page - 1) * pageSize,
	})
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	hasNext := len(msgs) > pageSize
	if hasNext {
		msgs = msgs[:pageSize]
	}

	data := h.navData()
	data["Messages"] = msgs
	data["AccountID"] = accountID
	data["Query"] = q.Get("q")
	data["View"] = view
	data["PageNum"] = page

	base := url.Values{}
	if accountID > 0 {
		base.Set("account", strconv.FormatInt(accountID, 10))
	}
	if q.Get("q") != "" {
		base.Set("q", q.Get("q"))
	}
	if page > 1 {
		base.Set("page", strconv.Itoa(page))
	}
	baseURL := "/?"
	if len(base) > 0 {
		baseURL += base.Encode() + "&"
	}
	data["BaseURL"] = baseURL
	pageURL := func(p int) string {
		v := url.Values{}
		if accountID > 0 {
			v.Set("account", strconv.FormatInt(accountID, 10))
		}
		if q.Get("q") != "" {
			v.Set("q", q.Get("q"))
		}
		v.Set("view", view)
		if p > 1 {
			v.Set("page", strconv.Itoa(p))
		}
		return "/?" + v.Encode()
	}
	if page > 1 {
		data["PrevURL"] = pageURL(page - 1)
	}
	if hasNext {
		data["NextURL"] = pageURL(page + 1)
	}

	title := "聚合收件箱"
	if accountID > 0 {
		for _, a := range data["Accounts"].([]*core.Account) {
			if a.ID == accountID {
				title = a.Email
			}
		}
	} else {
		switch view {
		case "unseen":
			title = "未读邮件"
		case "flagged":
			title = "星标邮件"
		case "attach":
			title = "有附件"
		}
	}
	data["Title"] = title

	// Selected message for the reading pane.
	if id, _ := strconv.ParseInt(q.Get("id"), 10, 64); id > 0 {
		if m, err := h.svc.Store.GetMessage(id); err == nil {
			if !m.Seen && h.loadPrefs().AutoMarkRead {
				// Opening a message marks it read (and syncs \Seen back).
				// Local-first: even if the server sync fails (offline),
				// opening the message marks it read in the UI; the next
				// flag reconciliation settles the server state.
				_ = h.svc.MarkSeen(id, true)
				if err := h.svc.Store.SetMessageSeen(id, true); err == nil {
					m.Seen = true
					if c, ok := data["Counts"].(counts); ok && c.Unread > 0 {
						c.Unread--
						data["Counts"] = c
					}
					if au, ok := data["AcctUnread"].(map[int64]int); ok && au[m.AccountID] > 0 {
						au[m.AccountID]--
					}
					for _, lm := range msgs {
						if lm.ID == id {
							lm.Seen = true
						}
					}
				}
			}
			data["M"] = m
			self := url.Values{}
			if accountID > 0 {
				self.Set("account", strconv.FormatInt(accountID, 10))
			}
			if q.Get("q") != "" {
				self.Set("q", q.Get("q"))
			}
			self.Set("view", view)
			self.Set("id", strconv.FormatInt(id, 10))
			data["SelfURL"] = "/?" + self.Encode()
		}
	}
	h.render(w, "inbox", data)
}

func (h *Handler) mark(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	seen := r.FormValue("seen") == "1"
	if err := h.svc.MarkSeen(id, seen); err != nil {
		http.Error(w, "标记失败（同步回服务器出错）: "+err.Error(), 502)
		return
	}
	back := r.FormValue("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") {
		back = "/"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

var _ = fmt.Sprintf
