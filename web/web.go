// Package web is the server-rendered UI for YouShu.
package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/youshu/youshu/core"
	mcppkg "github.com/youshu/youshu/mcp"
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
	mux.HandleFunc("/message", h.guard(h.message))
	mux.HandleFunc("/accounts", h.guard(h.accounts))
	mux.HandleFunc("/accounts/add", h.guard(h.addAccount))
	mux.HandleFunc("/accounts/delete", h.guard(h.deleteAccount))
	mux.HandleFunc("/accounts/sync", h.guard(h.syncAccount))
	mux.HandleFunc("/mark", h.guard(h.mark))
	mux.HandleFunc("/settings", h.guard(h.settings))
	mux.HandleFunc("/settings/token", h.guard(h.createToken))
	mux.HandleFunc("/settings/token/delete", h.guard(h.deleteToken))
	mux.HandleFunc("/login", h.login)
	mux.HandleFunc("/setup", h.setup)
	mux.HandleFunc("/logout", h.logout)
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
			render(w, "setup", map[string]any{"Error": "口令至少 6 位"})
			return
		}
		h.svc.Store.SetSetting("admin_password_hash", hashPW(pw))
		h.newSession(w)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	render(w, "setup", nil)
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
		render(w, "login", map[string]any{"Error": "口令错误"})
		return
	}
	render(w, "login", nil)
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

func (h *Handler) inbox(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	accountID, _ := strconv.ParseInt(r.URL.Query().Get("account"), 10, 64)
	msgs, err := h.svc.Store.ListMessages(core.ListOptions{
		AccountID:  accountID,
		UnseenOnly: r.URL.Query().Get("unseen") == "1",
		Query:      r.URL.Query().Get("q"),
		Limit:      100,
	})
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	accounts, _ := h.svc.Store.ListAccounts()
	unread, _ := h.svc.Store.UnreadCount(0)
	render(w, "inbox", map[string]any{
		"Messages": msgs, "Accounts": accounts, "Unread": unread,
		"AccountID": accountID, "Query": r.URL.Query().Get("q"),
		"Unseen": r.URL.Query().Get("unseen") == "1",
	})
}

func (h *Handler) message(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	m, err := h.svc.Store.GetMessage(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	render(w, "message", map[string]any{"M": m})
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
	http.Redirect(w, r, r.FormValue("back"), http.StatusSeeOther)
}

func (h *Handler) accounts(w http.ResponseWriter, r *http.Request) {
	accounts, _ := h.svc.Store.ListAccounts()
	render(w, "accounts", map[string]any{"Accounts": accounts, "Error": r.URL.Query().Get("err"), "OK": r.URL.Query().Get("ok")})
}

func (h *Handler) addAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	port, _ := strconv.Atoi(r.FormValue("imap_port"))
	_, err := h.svc.AddAccount(
		r.FormValue("email"), r.FormValue("provider"),
		strings.TrimSpace(r.FormValue("imap_host")), port,
		r.FormValue("auth_code"), core.HistoryRange(r.FormValue("history_range")),
	)
	if err != nil {
		http.Redirect(w, r, "/accounts?err="+template.URLQueryEscaper(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/accounts?ok=账号已添加，正在后台同步", http.StatusSeeOther)
}

func (h *Handler) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	h.svc.Store.DeleteAccount(id)
	http.Redirect(w, r, "/accounts", http.StatusSeeOther)
}

func (h *Handler) syncAccount(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	go h.svc.SyncAccount(id)
	http.Redirect(w, r, "/accounts?ok=已触发同步", http.StatusSeeOther)
}

func (h *Handler) settings(w http.ResponseWriter, r *http.Request) {
	tokens, _ := h.svc.Store.ListMCPTokens()
	render(w, "settings", map[string]any{"Tokens": tokens, "NewToken": r.URL.Query().Get("token")})
}

func (h *Handler) createToken(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 24)
	rand.Read(b)
	token := "ys_" + hex.EncodeToString(b)
	scope := r.FormValue("scope")
	if scope != "read" && scope != "organize" && scope != "send" {
		scope = "read"
	}
	name := r.FormValue("name")
	if name == "" {
		name = "mcp"
	}
	if err := h.svc.Store.CreateMCPToken(name, mcppkg.HashToken(token), scope); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	// Shown once via query param on the settings page (local UI only).
	http.Redirect(w, r, "/settings?token="+token, http.StatusSeeOther)
}

func (h *Handler) deleteToken(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	h.svc.Store.DeleteMCPToken(id)
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

var _ = fmt.Sprintf
