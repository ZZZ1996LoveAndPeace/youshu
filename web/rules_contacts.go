package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/youshu/youshu/core"
)

// --- 收信分类规则 ---

func (h *Handler) settingsRules(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("rules")
	flash(data, r)
	rules, _ := h.svc.Store.ListRules()
	data["Rules"] = rules
	data["Templates"] = core.RuleTemplates()
	logs, _ := h.svc.Store.ListRuleLogs(20)
	data["RuleLogs"] = logs
	data["ManualLimit"] = core.ManualRuleScopeLimit
	h.render(w, "settings_rules", data)
}

// ruleForm is the rule edit page state.
type ruleForm struct {
	ID         int64
	Name       string
	Enabled    bool
	MatchMode  string
	Conditions []core.RuleCondition
	MarkRead   bool
	Star       bool
	SkipNotify bool
	Terminal   string // "" | move | archive | delete
	MoveFolder string
}

func formFromRule(r *core.Rule) ruleForm {
	f := ruleForm{ID: r.ID, Name: r.Name, Enabled: r.Enabled,
		MatchMode: r.MatchMode, Conditions: r.Conditions}
	for _, a := range r.Actions {
		switch a.Type {
		case core.ActionMarkRead:
			f.MarkRead = true
		case core.ActionStar:
			f.Star = true
		case core.ActionSkipNotify:
			f.SkipNotify = true
		case core.ActionMove:
			f.Terminal, f.MoveFolder = "move", a.Folder
		case core.ActionArchive:
			f.Terminal = "archive"
		case core.ActionDelete:
			f.Terminal = "delete"
		}
	}
	if len(f.Conditions) == 0 {
		f.Conditions = []core.RuleCondition{{Field: core.CondSubjectContains}}
	}
	return f
}

func (h *Handler) ruleFormPage(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("rules")
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	form := ruleForm{Enabled: true, MatchMode: core.RuleMatchAll,
		Conditions: []core.RuleCondition{{Field: core.CondSubjectContains}}}
	if id > 0 {
		rule, err := h.svc.Store.GetRule(id)
		if err != nil {
			http.Redirect(w, r, "/settings/rules?err=规则不存在", http.StatusSeeOther)
			return
		}
		form = formFromRule(rule)
	}
	data["Form"] = form
	h.render(w, "rule_form", data)
}

func (h *Handler) saveRule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	r.ParseForm()
	rule := &core.Rule{
		Name:      r.FormValue("name"),
		Enabled:   r.FormValue("enabled") == "1",
		MatchMode: r.FormValue("match_mode"),
	}
	rule.ID, _ = strconv.ParseInt(r.FormValue("id"), 10, 64)
	fields, values := r.Form["cond_field"], r.Form["cond_value"]
	for i, field := range fields {
		value := ""
		if i < len(values) {
			value = strings.TrimSpace(values[i])
		}
		if value == "" && field != core.CondHasAttachment {
			continue
		}
		rule.Conditions = append(rule.Conditions, core.RuleCondition{Field: field, Value: value})
	}
	if r.FormValue("act_mark_read") == "1" {
		rule.Actions = append(rule.Actions, core.RuleAction{Type: core.ActionMarkRead})
	}
	if r.FormValue("act_star") == "1" {
		rule.Actions = append(rule.Actions, core.RuleAction{Type: core.ActionStar})
	}
	if r.FormValue("act_skip_notify") == "1" {
		rule.Actions = append(rule.Actions, core.RuleAction{Type: core.ActionSkipNotify})
	}
	switch r.FormValue("terminal") {
	case "move":
		rule.Actions = append(rule.Actions, core.RuleAction{Type: core.ActionMove, Folder: r.FormValue("move_folder")})
	case "archive":
		rule.Actions = append(rule.Actions, core.RuleAction{Type: core.ActionArchive})
	case "delete":
		rule.Actions = append(rule.Actions, core.RuleAction{Type: core.ActionDelete})
	}
	if _, err := h.svc.Store.SaveRule(rule); err != nil {
		data := h.settingsData("rules")
		data["Form"] = formFromRule(rule)
		data["Error"] = err.Error()
		h.render(w, "rule_form", data)
		return
	}
	http.Redirect(w, r, "/settings/rules?ok=规则已保存（对之后到达的新邮件生效）", http.StatusSeeOther)
}

func (h *Handler) deleteRule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err := h.svc.Store.DeleteRule(id); err != nil {
		http.Redirect(w, r, "/settings/rules?err="+err.Error(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/rules?ok=规则已删除", http.StatusSeeOther)
}

func (h *Handler) toggleRule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	rule, err := h.svc.Store.GetRule(id)
	if err == nil {
		h.svc.Store.SetRuleEnabled(id, !rule.Enabled)
	}
	http.Redirect(w, r, "/settings/rules", http.StatusSeeOther)
}

func (h *Handler) moveRule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	dir, _ := strconv.Atoi(r.FormValue("dir"))
	h.svc.Store.MoveRule(id, dir)
	http.Redirect(w, r, "/settings/rules", http.StatusSeeOther)
}

func (h *Handler) addRuleTemplate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if _, err := h.svc.Store.AddRuleTemplate(r.FormValue("key")); err != nil {
		http.Redirect(w, r, "/settings/rules?err="+err.Error(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/rules?ok=模板规则已添加，可点「编辑」调整", http.StatusSeeOther)
}

// applyRuleExisting runs a rule over existing INBOX mail (explicit,
// scope stated in the UI confirm text).
func (h *Handler) applyRuleExisting(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	report, err := h.svc.ApplyRuleToExisting(id)
	if err != nil {
		http.Redirect(w, r, "/settings/rules?err="+err.Error(), http.StatusSeeOther)
		return
	}
	msg := fmt.Sprintf("已对现有邮件执行（%s）：扫描 %d 封，命中 %d 封", report.Scope, report.Scanned, report.Matched)
	if report.Failed > 0 {
		msg += fmt.Sprintf("，失败 %d 次（见下方失败记录）", report.Failed)
	}
	http.Redirect(w, r, "/settings/rules?ok="+msg, http.StatusSeeOther)
}

// --- 通讯录 ---

func (h *Handler) settingsContacts(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("contacts")
	flash(data, r)
	q := r.URL.Query().Get("q")
	group := r.URL.Query().Get("group")
	contacts, _ := h.svc.Store.ListContacts(q, group)
	data["Contacts"] = contacts
	groups, _ := h.svc.Store.ContactGroups()
	data["Groups"] = groups
	data["Query"] = q
	data["Group"] = group
	form := core.Contact{}
	if id, _ := strconv.ParseInt(r.URL.Query().Get("edit"), 10, 64); id > 0 {
		if c, err := h.svc.Store.GetContact(id); err == nil {
			form = *c
		}
	}
	data["Form"] = form
	h.render(w, "settings_contacts", data)
}

func (h *Handler) saveContact(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	c := &core.Contact{
		Name: r.FormValue("name"), Email: r.FormValue("email"),
		Note: r.FormValue("note"), Group: r.FormValue("group"),
	}
	c.ID, _ = strconv.ParseInt(r.FormValue("id"), 10, 64)
	if c.ID > 0 {
		if old, err := h.svc.Store.GetContact(c.ID); err == nil {
			c.Source = old.Source
		}
	}
	if _, err := h.svc.Store.SaveContact(c); err != nil {
		http.Redirect(w, r, "/settings/contacts?err="+err.Error(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/contacts?ok=联系人已保存", http.StatusSeeOther)
}

func (h *Handler) deleteContact(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err := h.svc.Store.DeleteContact(id); err != nil {
		http.Redirect(w, r, "/settings/contacts?err="+err.Error(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/contacts?ok=联系人已删除", http.StatusSeeOther)
}

func (h *Handler) extractContacts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	report, err := h.svc.Store.ExtractContacts(100)
	if err != nil {
		http.Redirect(w, r, "/settings/contacts?err=提取失败："+err.Error(), http.StatusSeeOther)
		return
	}
	msg := fmt.Sprintf("提取完成：发现 %d 位往来联系人，新增 %d、更新频次 %d（按往来频次取前 %d，自己的邮箱已排除）",
		report.Scanned, report.Added, report.Updated, report.Limit)
	http.Redirect(w, r, "/settings/contacts?ok="+msg, http.StatusSeeOther)
}

func (h *Handler) exportContacts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"youshu-contacts.csv\"")
	h.svc.Store.ExportContactsCSV(w)
}

func (h *Handler) importContacts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	file, _, err := r.FormFile("csv")
	if err != nil {
		http.Redirect(w, r, "/settings/contacts?err=请选择 CSV 文件", http.StatusSeeOther)
		return
	}
	defer file.Close()
	report, err := h.svc.Store.ImportContactsCSV(file)
	if err != nil {
		http.Redirect(w, r, "/settings/contacts?err="+err.Error(), http.StatusSeeOther)
		return
	}
	msg := fmt.Sprintf("导入完成：新增 %d、更新 %d、跳过 %d", report.Added, report.Updated, report.Skipped)
	if len(report.Errors) > 0 {
		msg += "；" + strings.Join(report.Errors, "；")
	}
	http.Redirect(w, r, "/settings/contacts?ok="+msg, http.StatusSeeOther)
}

// suggestContacts serves compose recipient autocomplete.
func (h *Handler) suggestContacts(w http.ResponseWriter, r *http.Request) {
	contacts, _ := h.svc.Store.SearchContacts(r.URL.Query().Get("q"), 8)
	type item struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	out := []item{}
	for _, c := range contacts {
		out = append(out, item{c.Name, c.Email})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]any{"contacts": out})
}
