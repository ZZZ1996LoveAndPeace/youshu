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
	"time"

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
	mux.HandleFunc("/star", h.guard(h.star))
	mux.HandleFunc("/batch", h.guard(h.batch))
	mux.HandleFunc("/organize", h.guard(h.organize))
	mux.HandleFunc("/attachment", h.guard(h.attachment))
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
	mux.HandleFunc("/settings/notify", h.guard(h.settingsNotify))
	mux.HandleFunc("/settings/notify/save", h.guard(h.saveNotify))
	mux.HandleFunc("/settings/notify/test", h.guard(h.testNotify))
	// Backup & restore + account export.
	mux.HandleFunc("/settings/backup", h.guard(h.settingsBackup))
	mux.HandleFunc("/settings/backup/create", h.guard(h.createBackup))
	mux.HandleFunc("/settings/backup/download", h.guard(h.downloadBackup))
	mux.HandleFunc("/settings/backup/delete", h.guard(h.deleteBackup))
	mux.HandleFunc("/settings/backup/schedule", h.guard(h.saveBackupSchedule))
	mux.HandleFunc("/settings/backup/restore", h.guard(h.restoreBackup))
	mux.HandleFunc("/settings/backup/restore/cancel", h.guard(h.cancelRestore))
	mux.HandleFunc("/settings/backup/export", h.guard(h.startExport))
	mux.HandleFunc("/settings/backup/export/status", h.guard(h.exportStatus))
	mux.HandleFunc("/settings/backup/export/download", h.guard(h.downloadExport))
	// Saved searches.
	mux.HandleFunc("/searches/save", h.guard(h.saveSearch))
	mux.HandleFunc("/searches/delete", h.guard(h.deleteSearch))
	// Rules + address book.
	mux.HandleFunc("/settings/rules", h.guard(h.settingsRules))
	mux.HandleFunc("/settings/rules/edit", h.guard(h.ruleFormPage))
	mux.HandleFunc("/settings/rules/save", h.guard(h.saveRule))
	mux.HandleFunc("/settings/rules/delete", h.guard(h.deleteRule))
	mux.HandleFunc("/settings/rules/toggle", h.guard(h.toggleRule))
	mux.HandleFunc("/settings/rules/move", h.guard(h.moveRule))
	mux.HandleFunc("/settings/rules/template", h.guard(h.addRuleTemplate))
	mux.HandleFunc("/settings/rules/apply", h.guard(h.applyRuleExisting))
	mux.HandleFunc("/settings/contacts", h.guard(h.settingsContacts))
	mux.HandleFunc("/settings/contacts/save", h.guard(h.saveContact))
	mux.HandleFunc("/settings/contacts/delete", h.guard(h.deleteContact))
	mux.HandleFunc("/settings/contacts/extract", h.guard(h.extractContacts))
	mux.HandleFunc("/settings/contacts/import", h.guard(h.importContacts))
	mux.HandleFunc("/settings/contacts/export", h.guard(h.exportContacts))
	mux.HandleFunc("/contacts/suggest", h.guard(h.suggestContacts))
	// Live unread-badge refresh (SSE fed by core new-mail events).
	mux.HandleFunc("/events", h.guard(h.events))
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
	foldersByAccount := map[int64][]*core.Folder{}
	if folders, err := h.svc.Store.ListFolders(0); err == nil {
		for _, f := range folders {
			if f.Selectable {
				foldersByAccount[f.AccountID] = append(foldersByAccount[f.AccountID], f)
			}
		}
	}
	// Nav folders: POP3 accounts only expose INBOX in the nav (their
	// Trash/Archive are local organize targets, reachable via the
	// move menu); IMAP accounts show all folders.
	navFolders := map[int64][]*core.Folder{}
	for _, a := range accounts {
		for _, f := range foldersByAccount[a.ID] {
			if a.IsPOP3() && f.Name != "INBOX" {
				continue
			}
			navFolders[a.ID] = append(navFolders[a.ID], f)
		}
	}
	savedSearches, _ := h.svc.Store.ListSavedSearches()
	return map[string]any{
		"Accounts": accounts, "AcctUnread": acctUnread,
		"SavedSearches": savedSearches, "Query": "", "HighlightTerms": []string(nil),
		"Counts":              counts{total, unread, flagged, attach},
		"DraftCount":          draftCount,
		"FoldersByAccount":    foldersByAccount,
		"NavFoldersByAccount": navFolders,
		"SyncStatuses":        h.svc.AccountStatuses(),
		"View":                "all", "AccountID": int64(0), "Folder": "", "Page": "",
	}
}

func (h *Handler) inbox(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/message" {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	accountID, _ := strconv.ParseInt(q.Get("account"), 10, 64)
	folder := q.Get("folder")
	view := q.Get("view")
	if q.Get("unseen") == "1" { // v0.1 link compat
		view = "unseen"
	}
	switch view {
	case "unseen", "flagged", "attach":
	default:
		view = "all"
	}
	if folder != "" && accountID == 0 {
		folder = "" // folder view is always per-account
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize := h.loadPrefs().PageSize
	opts := core.ListOptions{
		AccountID:   accountID,
		UnseenOnly:  view == "unseen" && folder == "",
		FlaggedOnly: view == "flagged" && folder == "",
		AttachOnly:  view == "attach" && folder == "",
		Query:       q.Get("q"),
		Limit:       pageSize + 1,
		Offset:      (page - 1) * pageSize,
	}
	if folder != "" {
		opts.Folder = folder
		// User folders sync on demand; trigger a background sync
		// when never synced or stale beyond the account interval.
		if f, err := h.svc.Store.GetFolder(accountID, folder); err == nil && !f.AutoSync() {
			stale := f.LastSyncAt == nil
			if !stale {
				if acct, err := h.svc.Store.GetAccount(accountID); err == nil {
					interval := acct.SyncIntervalMin
					if interval <= 0 {
						interval = 5
					}
					stale = time.Since(*f.LastSyncAt) > time.Duration(interval)*time.Minute
				}
			}
			if stale {
				go h.svc.SyncFolder(accountID, folder)
			}
		}
	} else if view == "flagged" || view == "attach" {
		opts.ExcludeTrashJunk = true
	} else if strings.TrimSpace(q.Get("q")) != "" {
		// Search spans all folders; trash/junk only when the query
		// explicitly targets a folder (folder:trash etc.).
		if sq, err := core.ParseSearchQuery(q.Get("q")); err == nil && sq.Folder == "" {
			opts.ExcludeTrashJunk = true
		}
	} else {
		opts.InboxOnly = true
	}
	msgs, err := h.svc.Store.ListMessages(opts)
	searchErr := ""
	if err != nil {
		// e.g. malformed before:/after: date — show, don't 500.
		searchErr = "搜索条件有误：" + err.Error()
		msgs = nil
	}
	hasNext := len(msgs) > pageSize
	if hasNext {
		msgs = msgs[:pageSize]
	}

	data := h.navData()
	data["Messages"] = msgs
	data["AccountID"] = accountID
	data["Folder"] = folder
	data["Query"] = q.Get("q")
	if sq, err := core.ParseSearchQuery(q.Get("q")); err == nil {
		data["HighlightTerms"] = sq.HighlightTerms()
	}
	data["View"] = view
	data["PageNum"] = page
	data["Error"] = q.Get("err")
	if searchErr != "" {
		data["Error"] = searchErr
	}
	data["OK"] = q.Get("ok")

	mkURL := func(p int, withID int64) string {
		v := url.Values{}
		if accountID > 0 {
			v.Set("account", strconv.FormatInt(accountID, 10))
		}
		if folder != "" {
			v.Set("folder", folder)
		}
		if q.Get("q") != "" {
			v.Set("q", q.Get("q"))
		}
		if folder == "" {
			v.Set("view", view)
		}
		if p > 1 {
			v.Set("page", strconv.Itoa(p))
		}
		if withID > 0 {
			v.Set("id", strconv.FormatInt(withID, 10))
		}
		if len(v) == 0 {
			return "/"
		}
		return "/?" + v.Encode()
	}
	// BaseURL keeps current scope; templates append view=/id= params.
	base := url.Values{}
	if accountID > 0 {
		base.Set("account", strconv.FormatInt(accountID, 10))
	}
	if folder != "" {
		base.Set("folder", folder)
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
	data["ListURL"] = mkURL(page, 0)
	if page > 1 {
		data["PrevURL"] = mkURL(page-1, 0)
	}
	if hasNext {
		data["NextURL"] = mkURL(page+1, 0)
	}

	title := "聚合收件箱"
	if strings.TrimSpace(q.Get("q")) != "" && folder == "" {
		title = "搜索结果"
	}
	isTrash := false
	if folder != "" {
		title = core.DecodeMailboxName(folder)
		if f, err := h.svc.Store.GetFolder(accountID, folder); err == nil {
			title = f.Label()
			isTrash = f.SpecialUse == core.FolderTrash
			data["FolderInfo"] = f
		}
	} else if accountID > 0 {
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
	data["IsTrash"] = isTrash
	// POP3 hints: organize state is local-only for these accounts.
	data["AccountIsPOP3"] = false
	if accountID > 0 {
		if acct, err := h.svc.Store.GetAccount(accountID); err == nil && acct.IsPOP3() {
			data["AccountIsPOP3"] = true
		}
	}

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
					if c, ok := data["Counts"].(counts); ok && c.Unread > 0 && m.Folder == "INBOX" {
						c.Unread--
						data["Counts"] = c
					}
					if au, ok := data["AcctUnread"].(map[int64]int); ok && au[m.AccountID] > 0 && m.Folder == "INBOX" {
						au[m.AccountID]--
					}
					for _, lm := range msgs {
						if lm.ID == id {
							lm.Seen = true
						}
					}
				}
			}
			if m.HasAttach && len(m.Attachments) == 0 {
				// Pre-v0.5 mail: backfill attachment metadata once.
				if atts, err := h.svc.EnsureAttachments(id); err == nil {
					m.Attachments = atts
				}
			}
			data["M"] = m
			data["MIsPOP3"] = false
			if acct, err := h.svc.Store.GetAccount(m.AccountID); err == nil && acct.IsPOP3() {
				data["MIsPOP3"] = true
			}
			data["SelfURL"] = mkURL(page, id)
			if f, err := h.svc.Store.GetFolder(m.AccountID, m.Folder); err == nil {
				data["MInTrash"] = f.SpecialUse == core.FolderTrash
				data["MFolderLabel"] = f.Label()
			} else {
				data["MFolderLabel"] = core.DecodeMailboxName(m.Folder)
			}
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

// backURL validates a local redirect target from a form.
func backURL(r *http.Request) string {
	back := r.FormValue("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") {
		return "/"
	}
	return back
}

// withFlash appends an ok/err flash message to a local URL.
func withFlash(back, key, msg string) string {
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	return back + sep + key + "=" + url.QueryEscape(msg)
}

func (h *Handler) star(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	m, err := h.svc.Store.GetMessage(id)
	if err != nil {
		http.Redirect(w, r, withFlash(backURL(r), "err", "邮件不存在"), http.StatusSeeOther)
		return
	}
	if err := h.svc.MarkFlagged(id, !m.Flagged); err != nil {
		http.Redirect(w, r, withFlash(backURL(r), "err", "星标同步失败: "+err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, backURL(r), http.StatusSeeOther)
}

// organize handles single-message move/delete/archive/purge from the
// reading pane.
func (h *Handler) organize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	op := r.FormValue("op")
	var err error
	var okMsg string
	switch op {
	case "move":
		err = h.svc.MoveMessage(id, r.FormValue("dest"))
		okMsg = "已移动"
	case "delete":
		err = h.svc.DeleteMessage(id)
		okMsg = "已删除（移到回收站；无回收站的账号为服务器标记删除并本地隐藏）"
	case "archive":
		err = h.svc.ArchiveMessage(id)
		okMsg = "已归档"
	case "purge":
		err = h.svc.PurgeMessage(id)
		okMsg = "已彻底删除"
	default:
		err = fmt.Errorf("未知操作")
	}
	// After move/delete/archive/purge the message leaves this list;
	// return to the list URL (back without id).
	back := backURL(r)
	if u, perr := url.Parse(back); perr == nil {
		qq := u.Query()
		qq.Del("id")
		u.RawQuery = qq.Encode()
		back = u.String()
	}
	if err != nil {
		http.Redirect(w, r, withFlash(back, "err", err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, withFlash(back, "ok", okMsg), http.StatusSeeOther)
}

// batch applies a bulk action to checked messages.
func (h *Handler) batch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	r.ParseForm()
	var ids []int64
	for _, v := range r.Form["ids"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	back := backURL(r)
	if len(ids) == 0 {
		http.Redirect(w, r, withFlash(back, "err", "先勾选要操作的邮件"), http.StatusSeeOther)
		return
	}
	op := r.FormValue("op")
	res := h.svc.BatchOrganize(ids, op, r.FormValue("dest"))
	msg := fmt.Sprintf("批量操作完成：成功 %d 封", res.OK)
	if res.Failed > 0 {
		msg += fmt.Sprintf("，失败 %d 封（%s）", res.Failed, res.FirstError())
	}
	if res.Note != "" {
		msg += "。" + res.Note
	}
	key := "ok"
	if res.Failed > 0 && res.OK == 0 {
		key = "err"
	}
	http.Redirect(w, r, withFlash(back, key, msg), http.StatusSeeOther)
}

// attachment downloads one attachment (fetched on demand, cached).
func (h *Handler) attachment(w http.ResponseWriter, r *http.Request) {
	msgID, _ := strconv.ParseInt(r.URL.Query().Get("message"), 10, 64)
	attID, _ := strconv.ParseInt(r.URL.Query().Get("att"), 10, 64)
	filename, contentType, data, err := h.svc.DownloadAttachment(msgID, attID)
	if err != nil {
		http.Error(w, "附件下载失败: "+err.Error(), 502)
		return
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition",
		"attachment; filename*=UTF-8''"+url.PathEscape(filename))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}
