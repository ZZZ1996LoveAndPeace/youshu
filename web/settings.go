package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/youshu/youshu/core"
	mcppkg "github.com/youshu/youshu/mcp"
)

// prefs are the appearance/reading settings, stored server-side.
type prefs struct {
	Theme        string // auto | light | dark
	Density      string // comfortable | compact
	AutoMarkRead bool
	PageSize     int
}

func (h *Handler) loadPrefs() prefs {
	p := prefs{Theme: "auto", Density: "comfortable", AutoMarkRead: true, PageSize: 50}
	st := h.svc.Store
	if v := st.GetSettingDefault("ui_theme", ""); v == "light" || v == "dark" || v == "auto" {
		p.Theme = v
	}
	if v := st.GetSettingDefault("ui_density", ""); v == "compact" || v == "comfortable" {
		p.Density = v
	}
	if v, ok := st.GetSetting("auto_mark_read"); ok {
		p.AutoMarkRead = v == "1"
	}
	if n, err := strconv.Atoi(st.GetSettingDefault("page_size", "")); err == nil {
		switch n {
		case 20, 50, 100:
			p.PageSize = n
		}
	}
	return p
}

// settingsData builds nav data + settings-center sub-nav state.
func (h *Handler) settingsData(section string) map[string]any {
	data := h.navData()
	data["Page"] = "settings"
	data["Section"] = section
	data["Error"] = ""
	data["OK"] = ""
	return data
}

func flash(data map[string]any, r *http.Request) {
	data["Error"] = r.URL.Query().Get("err")
	data["OK"] = r.URL.Query().Get("ok")
}

// --- 外观与阅读 ---

func (h *Handler) settingsAppearance(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("appearance")
	flash(data, r)
	data["Prefs"] = h.loadPrefs()
	h.render(w, "settings_appearance", data)
}

func (h *Handler) saveAppearance(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	st := h.svc.Store
	theme := r.FormValue("theme")
	if theme != "light" && theme != "dark" {
		theme = "auto"
	}
	density := r.FormValue("density")
	if density != "compact" {
		density = "comfortable"
	}
	pageSize := r.FormValue("page_size")
	if pageSize != "20" && pageSize != "100" {
		pageSize = "50"
	}
	st.SetSetting("ui_theme", theme)
	st.SetSetting("ui_density", density)
	st.SetSetting("page_size", pageSize)
	if r.FormValue("auto_mark_read") == "1" {
		st.SetSetting("auto_mark_read", "1")
	} else {
		st.SetSetting("auto_mark_read", "0")
	}
	http.Redirect(w, r, "/settings?ok=外观设置已保存，立即生效", http.StatusSeeOther)
}

// --- 邮箱与签名 ---

func (h *Handler) settingsAccounts(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("accounts")
	flash(data, r)
	h.render(w, "settings_accounts", data)
}

func (h *Handler) saveSignature(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err := h.svc.Store.UpdateAccountSignature(id, r.FormValue("signature"), strings.TrimSpace(r.FormValue("default_bcc"))); err != nil {
		http.Redirect(w, r, "/settings/accounts?err="+err.Error(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/accounts?ok=账号设置已保存", http.StatusSeeOther)
}

// accountForm is the add/edit account form state.
type accountForm struct {
	ID               int64
	Email            string
	DisplayName      string
	Provider         string
	Protocol         string
	IMAPHost         string
	IMAPPort         int
	IMAPSecurity     string
	IdleEnabled      bool
	POP3Host         string
	POP3Port         int
	POP3Security     string
	POP3DeletePolicy string
	SMTPHost         string
	SMTPPort         int
	SMTPSecurity     string
	SyncIntervalMin  int
	HistoryRange     string
	Signature        string
	DefaultBCC       string
}

func formFromAccount(a *core.Account) accountForm {
	return accountForm{
		ID: a.ID, Email: a.Email, DisplayName: a.DisplayName, Provider: a.Provider,
		Protocol: a.Protocol, IMAPHost: a.IMAPHost, IMAPPort: a.IMAPPort, IMAPSecurity: a.IMAPSecurity,
		IdleEnabled: a.IdleEnabled, POP3Host: a.POP3Host, POP3Port: a.POP3Port,
		POP3Security: a.POP3Security, POP3DeletePolicy: a.POP3DeletePolicy,
		SMTPHost: a.SMTPHost, SMTPPort: a.SMTPPort, SMTPSecurity: a.SMTPSecurity,
		SyncIntervalMin: a.SyncIntervalMin, HistoryRange: string(a.HistoryRange),
		Signature: a.Signature, DefaultBCC: a.DefaultBCC,
	}
}

func formFromRequest(r *http.Request) accountForm {
	atoi := func(k string) int { n, _ := strconv.Atoi(r.FormValue(k)); return n }
	return accountForm{
		ID:               int64(atoi("id")),
		Email:            strings.TrimSpace(r.FormValue("email")),
		DisplayName:      strings.TrimSpace(r.FormValue("display_name")),
		Provider:         r.FormValue("provider"),
		Protocol:         r.FormValue("protocol"),
		IMAPHost:         strings.TrimSpace(r.FormValue("imap_host")),
		IMAPPort:         atoi("imap_port"),
		IMAPSecurity:     r.FormValue("imap_security"),
		IdleEnabled:      r.FormValue("idle_enabled") == "1",
		POP3Host:         strings.TrimSpace(r.FormValue("pop3_host")),
		POP3Port:         atoi("pop3_port"),
		POP3Security:     r.FormValue("pop3_security"),
		POP3DeletePolicy: r.FormValue("pop3_delete_policy"),
		SMTPHost:         strings.TrimSpace(r.FormValue("smtp_host")),
		SMTPPort:         atoi("smtp_port"),
		SMTPSecurity:     r.FormValue("smtp_security"),
		SyncIntervalMin:  atoi("sync_interval_min"),
		HistoryRange:     r.FormValue("history_range"),
		Signature:        r.FormValue("signature"),
		DefaultBCC:       strings.TrimSpace(r.FormValue("default_bcc")),
	}
}

func (f accountForm) input(authCode string) core.AccountInput {
	idle := f.IdleEnabled
	return core.AccountInput{
		Email: f.Email, DisplayName: f.DisplayName, Provider: f.Provider, Protocol: f.Protocol,
		IMAPHost: f.IMAPHost, IMAPPort: f.IMAPPort, IMAPSecurity: f.IMAPSecurity,
		IdleEnabled: &idle, POP3Host: f.POP3Host, POP3Port: f.POP3Port,
		POP3Security: f.POP3Security, POP3DeletePolicy: f.POP3DeletePolicy,
		SMTPHost: f.SMTPHost, SMTPPort: f.SMTPPort, SMTPSecurity: f.SMTPSecurity,
		SyncIntervalMin: f.SyncIntervalMin, Signature: f.Signature, DefaultBCC: f.DefaultBCC,
		HistoryRange: core.HistoryRange(f.HistoryRange), AuthCode: authCode,
	}
}

func (h *Handler) accountFormPage(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("accounts")
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	form := accountForm{Provider: "qq", Protocol: "imap", IMAPSecurity: "ssl", SMTPSecurity: "ssl",
		IdleEnabled: true, POP3Security: "ssl", POP3DeletePolicy: core.POP3DeleteNever,
		SyncIntervalMin: 5, HistoryRange: "90d"}
	if id > 0 {
		a, err := h.svc.Store.GetAccount(id)
		if err != nil {
			http.Redirect(w, r, "/settings/accounts?err=账号不存在", http.StatusSeeOther)
			return
		}
		form = formFromAccount(a)
	} else {
		p := core.ProviderByID(form.Provider)
		form.IMAPHost, form.IMAPPort = p.IMAPHost, p.IMAPPort
		form.POP3Host, form.POP3Port = p.POP3Host, p.POP3Port
		form.SMTPHost, form.SMTPPort = p.SMTPHost, p.SMTPPort
	}
	data["Form"] = form
	data["Providers"] = core.Providers
	h.render(w, "account_form", data)
}

func (h *Handler) saveAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	form := formFromRequest(r)
	authCode := r.FormValue("auth_code")
	var err error
	if form.ID > 0 {
		_, err = h.svc.UpdateAccountFull(form.ID, form.input(authCode))
	} else {
		_, err = h.svc.AddAccountFull(form.input(authCode))
	}
	if err != nil {
		data := h.settingsData("accounts")
		data["Form"] = form
		data["Providers"] = core.Providers
		data["Error"] = err.Error()
		h.render(w, "account_form", data)
		return
	}
	http.Redirect(w, r, "/settings/accounts?ok=账号已保存，正在后台同步", http.StatusSeeOther)
}

// diagnoseAccount runs the step-by-step connection check and returns JSON
// for the form's inline diagnosis panel. Nothing is stored.
func (h *Handler) diagnoseAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	form := formFromRequest(r)
	authCode := r.FormValue("auth_code")
	// Editing with a blank auth code: diagnose with the stored one.
	if authCode == "" && form.ID > 0 {
		authCode, _ = h.svc.Store.AccountAuthCode(form.ID)
	}
	host, port, security := form.IMAPHost, form.IMAPPort, form.IMAPSecurity
	if form.Protocol == core.ProtocolPOP3 {
		host, port, security = form.POP3Host, form.POP3Port, form.POP3Security
		if host == "" {
			host, port = core.POP3Preset(form.Provider, form.Email)
		}
	} else if host == "" {
		host, port = core.ProviderPreset(form.Provider, form.Email)
	}
	steps := core.DiagnoseAccount(form.Protocol, form.Email, host, port, security, authCode)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]any{"steps": steps})
}

func (h *Handler) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	h.svc.DeleteAccount(id)
	http.Redirect(w, r, "/settings/accounts?ok=账号已删除", http.StatusSeeOther)
}

func (h *Handler) syncAccount(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	go h.svc.SyncAccount(id)
	back := r.FormValue("back")
	if back != "/settings/system" {
		back = "/settings/accounts"
	}
	http.Redirect(w, r, back+"?ok=已触发同步", http.StatusSeeOther)
}

func (h *Handler) syncAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	go h.svc.SyncAll()
	http.Redirect(w, r, "/settings/system?ok=已触发全部账号同步", http.StatusSeeOther)
}

// --- AI / MCP 接入 ---

func (h *Handler) settingsMCP(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("mcp")
	flash(data, r)
	tokens, _ := h.svc.Store.ListMCPTokens()
	data["Tokens"] = tokens
	data["MCPEnabled"] = h.svc.Store.GetSettingDefault("mcp_enabled", "1") == "1"
	h.render(w, "settings_mcp", data)
}

func (h *Handler) saveMCPEnabled(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if r.FormValue("mcp_enabled") == "1" {
		h.svc.Store.SetSetting("mcp_enabled", "1")
	} else {
		h.svc.Store.SetSetting("mcp_enabled", "0")
	}
	http.Redirect(w, r, "/settings/mcp?ok=MCP 服务设置已保存", http.StatusSeeOther)
}

func (h *Handler) createToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = "mcp"
	}
	var perms []string
	for _, p := range []string{core.PermMailRead, core.PermMailOrganize, core.PermMailSend, core.PermMailPurge, core.PermContactsRead} {
		if r.FormValue("perm_"+strings.ReplaceAll(p, ":", "_")) == "1" {
			perms = append(perms, p)
		}
	}
	// Legacy scope select fallback (old form / API compat).
	if len(perms) == 0 {
		perms = core.ScopePermissions(r.FormValue("scope"))
	}
	if len(perms) == 0 {
		perms = []string{core.PermMailRead}
	}
	// Organize/send imply read for tool usability.
	has := map[string]bool{}
	for _, p := range perms {
		has[p] = true
	}
	if (has[core.PermMailOrganize] || has[core.PermMailSend] || has[core.PermMailPurge]) && !has[core.PermMailRead] {
		perms = append([]string{core.PermMailRead}, perms...)
	}
	if has[core.PermMailPurge] && !has[core.PermMailOrganize] {
		perms = append(perms, core.PermMailOrganize)
	}
	b := make([]byte, 24)
	rand.Read(b)
	token := "ys_" + hex.EncodeToString(b)
	if err := h.svc.Store.CreateMCPTokenWithPermissions(name, mcppkg.HashToken(token), perms); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	// Rendered directly (not via redirect) so the token never lands in a URL.
	data := h.settingsData("mcp")
	tokens, _ := h.svc.Store.ListMCPTokens()
	data["Tokens"] = tokens
	data["MCPEnabled"] = h.svc.Store.GetSettingDefault("mcp_enabled", "1") == "1"
	data["NewToken"] = token
	data["NewTokenName"] = name
	data["ClientJSON"] = fmt.Sprintf(`{
  "mcpServers": {
    "youshu": {
      "url": "http://<NAS_IP>:18787/mcp",
      "headers": {
        "Authorization": "Bearer %s"
      }
    }
  }
}`, token)
	h.render(w, "settings_mcp", data)
}

func (h *Handler) deleteToken(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	h.svc.Store.DeleteMCPToken(id)
	http.Redirect(w, r, "/settings/mcp?ok=Token 已吊销", http.StatusSeeOther)
}

// --- 系统与诊断 ---

func (h *Handler) settingsSystem(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("system")
	flash(data, r)
	st := h.svc.Store
	data["Version"] = core.Version
	data["DataDir"] = st.DataDir()
	data["DBSize"] = humanBytes(st.DBSize())
	data["SchemaVersion"] = st.GetSettingDefault("schema_version", "-")
	h.render(w, "settings_system", data)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// --- 提醒（Webhook） ---

func (h *Handler) settingsNotify(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("notify")
	flash(data, r)
	cfg := core.LoadNotifyConfig(h.svc.Store)
	data["Notify"] = cfg
	data["NotifyKeywords"] = strings.Join(cfg.Keywords, ", ")
	data["NotifySenders"] = strings.Join(cfg.Senders, ", ")
	state, at := core.WebhookLastResult(h.svc.Store)
	data["WebhookLastState"] = state
	data["WebhookLastAt"] = at
	h.render(w, "settings_notify", data)
}

func notifyConfigFromRequest(r *http.Request) core.NotifyConfig {
	split := func(s string) []string {
		var out []string
		for _, part := range strings.FieldsFunc(s, func(c rune) bool {
			return c == ',' || c == '，' || c == '\n' || c == ';' || c == '；'
		}) {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
		return out
	}
	return core.NotifyConfig{
		Enabled:  r.FormValue("webhook_enabled") == "1",
		URL:      strings.TrimSpace(r.FormValue("webhook_url")),
		Headers:  r.FormValue("webhook_headers"),
		Keywords: split(r.FormValue("keywords")),
		Senders:  split(r.FormValue("senders")),
	}
}

func (h *Handler) saveNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if err := core.SaveNotifyConfig(h.svc.Store, notifyConfigFromRequest(r)); err != nil {
		http.Redirect(w, r, "/settings/notify?err="+err.Error(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/notify?ok=提醒设置已保存", http.StatusSeeOther)
}

// testNotify sends a test event with the form's current (possibly
// unsaved) configuration.
func (h *Handler) testNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if err := h.svc.SendTestWebhook(notifyConfigFromRequest(r)); err != nil {
		http.Redirect(w, r, "/settings/notify?err=测试发送失败："+err.Error(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/notify?ok=测试通知已发送，对方返回成功", http.StatusSeeOther)
}
