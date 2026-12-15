package web

import (
	"fmt"
	"hash/fnv"
	"html/template"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/youshu/youshu/core"
)

var tmpl = template.Must(template.New("youshu").Funcs(template.FuncMap{
	"date":          func(t time.Time) string { return t.Format("2006-01-02 15:04") },
	"fulldate":      func(t time.Time) string { return t.Format("2006年1月2日 15:04") },
	"reltime":       relTime,
	"initial":       initial,
	"avatar":        avatarColor,
	"sender":        senderName,
	"providerName":  func(id string) string { return core.ProviderByID(id).Name },
	"historyLabel":  historyLabel,
	"intervalLabel": intervalLabel,
	"permLabel":     permLabel,
	"hasPerm":       hasPerm,
	"providerHint":  func(id string) string { return core.ProviderByID(id).AuthHint },
	"sourceLabel":   sourceLabel,
	"fileSize": func(n int) string {
		switch {
		case n >= 1<<20:
			return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
		case n >= 1<<10:
			return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
		default:
			return fmt.Sprintf("%d B", n)
		}
	},
	"joinAddrs":   func(list []string) string { return strings.Join(list, ", ") },
	"ruleSummary": ruleSummary,
	"highlight":   highlightHTML,
	"condFields": func() []struct{ Value, Label string } {
		return []struct{ Value, Label string }{
			{core.CondFromContains, "发件人包含"},
			{core.CondFromEquals, "发件人等于（完整地址）"},
			{core.CondSubjectContains, "主题包含"},
			{core.CondBodyContains, "正文包含"},
			{core.CondAccountID, "收件账号（填账号 ID）"},
			{core.CondHasAttachment, "是否有附件（1=有 0=无）"},
		}
	},
}).Parse(layout + pages))

func render(w http.ResponseWriter, name string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if data == nil {
		data = map[string]any{}
	}
	if _, ok := data["Prefs"]; !ok {
		data["Prefs"] = prefs{Theme: "auto", Density: "comfortable", AutoMarkRead: true, PageSize: 50}
	}
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		http.Error(w, err.Error(), 500)
	}
}

func historyLabel(h core.HistoryRange) string {
	switch h {
	case core.HistoryAll:
		return "全部历史"
	case core.History30d:
		return "最近 30 天"
	case core.HistoryNew:
		return "仅新邮件"
	default:
		return "最近 90 天"
	}
}

func intervalLabel(min int) string {
	if min <= 0 {
		min = 5
	}
	return "每 " + itoa(min) + " 分钟"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func permLabel(p string) string {
	switch p {
	case core.PermMailRead:
		return "查/读邮件"
	case core.PermMailOrganize:
		return "整理标记"
	case core.PermMailSend:
		return "直接发信（高危）"
	case core.PermMailPurge:
		return "彻底删除（高危）"
	case core.PermContactsRead:
		return "读通讯录"
	}
	return p
}

func sourceLabel(s string) string {
	switch s {
	case core.SentSourceUI:
		return "界面发送"
	case core.SentSourceAIDirect:
		return "AI 直接发送"
	case core.SentSourceAIDraftOK:
		return "AI 草稿 · 已审批发送"
	case core.SentSourceAIDraftMCP:
		return "AI 草稿 · MCP 发送"
	case core.SentSourceUIDraftMCP:
		return "草稿 · MCP 发送"
	}
	return s
}

func hasPerm(perms []string, want string) bool {
	for _, p := range perms {
		if p == want {
			return true
		}
	}
	return false
}

// ruleSummary renders a one-line human description of a rule.
func ruleSummary(r *core.Rule) string {
	condLabel := map[string]string{
		core.CondFromContains: "发件人包含", core.CondFromEquals: "发件人等于",
		core.CondSubjectContains: "主题包含", core.CondBodyContains: "正文包含",
		core.CondAccountID: "收件账号ID", core.CondHasAttachment: "附件",
	}
	var conds []string
	for _, c := range r.Conditions {
		v := c.Value
		if c.Field == core.CondHasAttachment {
			if v == "1" {
				v = "有"
			} else {
				v = "无"
			}
		}
		conds = append(conds, condLabel[c.Field]+"「"+v+"」")
	}
	joiner := " 且 "
	if r.MatchMode == core.RuleMatchAny {
		joiner = " 或 "
	}
	actLabel := map[string]string{
		core.ActionMarkRead: "标已读", core.ActionStar: "星标",
		core.ActionArchive: "归档", core.ActionDelete: "删除到回收站",
		core.ActionSkipNotify: "跳过提醒",
	}
	var acts []string
	for _, a := range r.Actions {
		if a.Type == core.ActionMove {
			acts = append(acts, "移动到「"+a.Folder+"」")
		} else {
			acts = append(acts, actLabel[a.Type])
		}
	}
	return strings.Join(conds, joiner) + " → " + strings.Join(acts, "、")
}

// relTime renders list timestamps like mainstream mail clients.
func relTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	now := time.Now()
	lt := t.Local()
	switch {
	case lt.Year() == now.Year() && lt.YearDay() == now.YearDay():
		return lt.Format("15:04")
	case lt.Year() == now.Year():
		return lt.Format("1月2日")
	default:
		return lt.Format("2006/1/2")
	}
}

// highlightHTML escapes text and wraps case-insensitive occurrences
// of the search terms in <mark>. Escaping happens per segment, so
// message content can never inject markup (XSS-safe).
func highlightHTML(text string, terms []string) template.HTML {
	var clean []string
	for _, t := range terms {
		if strings.TrimSpace(t) != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 || text == "" {
		return template.HTML(template.HTMLEscapeString(text))
	}
	lower := strings.ToLower(text)
	if len(lower) != len(text) {
		// Lowercasing changed byte length (rare scripts): byte
		// offsets would misalign, skip highlighting.
		return template.HTML(template.HTMLEscapeString(text))
	}
	type span struct{ start, end int }
	var spans []span
	for _, t := range clean {
		lt := strings.ToLower(t)
		for i := 0; ; {
			j := strings.Index(lower[i:], lt)
			if j < 0 {
				break
			}
			spans = append(spans, span{i + j, i + j + len(lt)})
			i += j + len(lt)
		}
	}
	if len(spans) == 0 {
		return template.HTML(template.HTMLEscapeString(text))
	}
	// Merge overlapping spans (byte offsets are safe here: terms and
	// text are matched on the lowercased copy, whose byte layout
	// matches for the scripts mail subjects use; guard bounds anyway).
	for i := 0; i < len(spans); i++ {
		for j := i + 1; j < len(spans); j++ {
			if spans[j].start < spans[i].start {
				spans[i], spans[j] = spans[j], spans[i]
			}
		}
	}
	var b strings.Builder
	pos := 0
	for _, sp := range spans {
		if sp.start < pos || sp.end > len(text) {
			continue
		}
		b.WriteString(template.HTMLEscapeString(text[pos:sp.start]))
		b.WriteString("<mark>")
		b.WriteString(template.HTMLEscapeString(text[sp.start:sp.end]))
		b.WriteString("</mark>")
		pos = sp.end
	}
	b.WriteString(template.HTMLEscapeString(text[pos:]))
	return template.HTML(b.String())
}

func senderName(name, email, from string) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	if email != "" {
		return email
	}
	return strings.Trim(from, `"' `)
}

func initial(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "?"
	}
	r, _ := utf8.DecodeRuneInString(name)
	return strings.ToUpper(string(r))
}

var avatarPalette = []string{
	"#0e7c66", "#2563eb", "#7c3aed", "#db2777", "#ea580c",
	"#0891b2", "#65a30d", "#b45309", "#4f46e5", "#be185d",
}

func avatarColor(seed string) string {
	h := fnv.New32a()
	h.Write([]byte(seed))
	return avatarPalette[h.Sum32()%uint32(len(avatarPalette))]
}

const layout = `
{{define "head"}}<!DOCTYPE html><html lang="zh-CN" data-theme="{{.Prefs.Theme}}"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>邮枢 YouShu</title>
<style>
:root{color-scheme:light;
--bg:#f4f1ea;--panel:#fffdf8;--panel2:#faf6ee;--fg:#23201b;--muted:#8a8175;
--border:#e7dfd2;--accent:#0e7c66;--accent-fg:#fff;--hover:#f1eadd;--sel:#e3efe9;--unread-dot:#0e7c66;--badge:#0e7c66;
--chip:#efe8da;--danger:#c2410c;--shadow:0 1px 3px rgba(60,50,30,.08);--input:#fff}
@media(prefers-color-scheme:dark){:root[data-theme="auto"]{color-scheme:dark;
--bg:#171512;--panel:#201d19;--panel2:#26221d;--fg:#ece5d8;--muted:#a2988a;
--border:#38322a;--accent:#2ea88c;--hover:#2c2822;--sel:#22332c;
--chip:#322c24;--shadow:none;--input:#26221d}}
:root[data-theme="dark"]{color-scheme:dark;
--bg:#171512;--panel:#201d19;--panel2:#26221d;--fg:#ece5d8;--muted:#a2988a;
--border:#38322a;--accent:#2ea88c;--hover:#2c2822;--sel:#22332c;
--chip:#322c24;--shadow:none;--input:#26221d}
*{box-sizing:border-box}
html,body{height:100%}
body{font-family:system-ui,-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;
margin:0;color:var(--fg);background:var(--bg);font-size:15px;overflow:hidden}
a{color:inherit;text-decoration:none}
.muted{color:var(--muted);font-size:13px}.err{color:var(--danger)}.ok{color:var(--accent)}
mark{background:#fde68a;color:inherit;border-radius:2px;padding:0 1px}
:root[data-theme="dark"] mark{background:#92600a}
@media(prefers-color-scheme:dark){:root[data-theme="auto"] mark{background:#92600a}}
.nav .savedrow{display:flex;align-items:center}
.nav .savedrow a.item{flex:1;min-width:0}
.nav .saveddel button{border:0;background:transparent;color:var(--muted);padding:2px 6px}
.searchhint{font-size:12px;color:var(--muted);margin-top:6px;line-height:1.7}
.searchhint code{font-size:11px}
.savesearch{display:flex;gap:8px;margin-top:8px}
.savesearch input{flex:1;min-width:0}
input,select,button,textarea{font:inherit}
button{background:var(--accent);color:var(--accent-fg);border:0;border-radius:8px;
cursor:pointer;padding:8px 16px}
button.plain{background:transparent;color:var(--fg);border:1px solid var(--border);
padding:6px 12px;border-radius:8px}
button.plain:hover{background:var(--hover)}
button.danger{background:transparent;color:var(--danger);border:1px solid var(--border);
padding:6px 12px;border-radius:8px}
form.inline{display:inline}
input[type=text],input[type=email],input[type=password],input[type=search],input[type=number],select,textarea{
padding:8px 10px;border:1px solid var(--border);border-radius:8px;
background:var(--input);color:var(--fg)}
textarea{width:100%;resize:vertical}
label.f{display:block;margin:12px 0 4px;font-size:14px}
code{background:var(--chip);padding:1px 6px;border-radius:5px;word-break:break-all}
pre.code{background:var(--panel2);border:1px solid var(--border);border-radius:10px;
padding:14px;overflow-x:auto;font-size:13px;line-height:1.55}
/* ---- app shell: fixed viewport, each pane scrolls independently ---- */
.shell{display:grid;grid-template-columns:232px 380px minmax(0,1fr);
height:100vh;height:100dvh}
.shell>*{min-height:0;min-width:0}
.shell.settings{grid-template-columns:232px 208px minmax(0,1fr)}
.nav{background:var(--panel2);border-right:1px solid var(--border);
display:flex;flex-direction:column;overflow:hidden;min-height:0}
.navtop{flex:none;padding:16px 12px 8px;display:flex;flex-direction:column;gap:2px}
.navscroll{flex:1;min-height:0;overflow-y:auto;padding:0 12px 12px;
display:flex;flex-direction:column;gap:2px}
.navbottom{flex:none;padding:10px 12px 16px;border-top:1px solid var(--border);
display:flex;flex-direction:column;gap:2px}
.brand{font-size:20px;font-weight:700;padding:2px 10px 14px}
.brand small{font-size:12px;color:var(--muted);font-weight:400;margin-left:6px}
.nav a.item{display:flex;align-items:center;gap:8px;padding:8px 10px;border-radius:8px}
.nav a.item:hover{background:var(--hover)}
.nav a.item.active{background:var(--sel);font-weight:600}
.nav .count{margin-left:auto;background:var(--badge);color:#fff;font-size:12px;
border-radius:999px;padding:0 7px;line-height:18px;flex:none}
.nav .count.dim{background:var(--chip);color:var(--muted)}
.nav h4{margin:16px 10px 6px;font-size:12px;color:var(--muted);font-weight:600}
.nav .acctrow{display:flex;align-items:center}
.nav .accttoggle{background:transparent;color:var(--muted);border:0;cursor:pointer;
padding:6px 2px 6px 4px;font-size:11px;line-height:1;flex:none;
transition:transform .15s}
.nav .accttoggle:hover{color:var(--fg)}
.nav .acctgroup.expanded .accttoggle{transform:rotate(90deg)}
.nav .acctgroup:not(.expanded) .folders{display:none}
.nav .acct{flex:1;min-width:0;display:flex;align-items:center;gap:8px;padding:7px 8px;border-radius:8px;
font-size:14px;word-break:break-all}
.nav .acct:hover{background:var(--hover)}
.nav .acct.active{background:var(--sel);font-weight:600}
.nav .dot{width:8px;height:8px;border-radius:50%;flex:none}
.syncdot{width:8px;height:8px;border-radius:50%;flex:none;background:#b8ad9c}
.syncdot.idle{background:#16a34a;box-shadow:0 0 0 3px rgba(22,163,74,.18)}
.syncdot.idle-connecting{background:#d97706}
.syncdot.idle-backoff{background:#dc2626}
.syncdot.polling{background:#94a3b8}
.syncdot.pop3{background:#7c3aed}
.syncdot.inline{display:inline-block;vertical-align:1px;margin-right:5px}
.nav .spacer{flex:1}
/* ---- list pane ---- */
.listpane{background:var(--panel);border-right:1px solid var(--border);
display:flex;flex-direction:column}
.listhead{padding:14px 16px 10px;border-bottom:1px solid var(--border);flex:none}
.listhead h2{margin:0 0 10px;font-size:18px}
.searchrow{display:flex;gap:8px}.searchrow input{flex:1;min-width:0}
.filters{display:flex;gap:6px;margin-top:10px;flex-wrap:wrap}
.filters a{padding:4px 12px;border-radius:999px;background:var(--chip);font-size:13px}
.filters a.active{background:var(--accent);color:var(--accent-fg)}
.msglist{overflow-y:auto;flex:1;min-height:0}
.msg{display:flex;gap:10px;padding:12px 16px;border-bottom:1px solid var(--border)}
.msg:hover{background:var(--hover)}
.msg.sel{background:var(--sel)}
.msg .avatar{width:38px;height:38px;border-radius:50%;color:#fff;flex:none;
display:flex;align-items:center;justify-content:center;font-weight:600;font-size:16px}
.msg .main{flex:1;min-width:0}
.msg .row1{display:flex;align-items:baseline;gap:6px}
.msg .from{font-weight:500;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.msg.unseen .from,.msg.unseen .subj{font-weight:700}
.msg .time{margin-left:auto;color:var(--muted);font-size:12px;flex:none}
.msg .subj{display:block;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;margin-top:1px}
.msg .snip{display:block;color:var(--muted);font-size:13px;white-space:nowrap;overflow:hidden;
text-overflow:ellipsis;margin-top:1px}
.msg .udot{width:8px;height:8px;border-radius:50%;background:var(--unread-dot);
flex:none;align-self:center}
body.density-compact .msg{padding:7px 14px}
body.density-compact .msg .avatar{width:30px;height:30px;font-size:13px}
body.density-compact .msg .snip{display:none}
.nav .folders{margin:2px 0 8px 18px;display:flex;flex-direction:column;gap:1px}
.nav .folders a{display:flex;align-items:center;gap:6px;padding:5px 10px;border-radius:7px;
font-size:13.5px;color:var(--muted)}
.nav .folders a:hover{background:var(--hover);color:var(--fg)}
.nav .folders a.active{background:var(--sel);color:var(--fg);font-weight:600}
.batchbar{display:flex;gap:6px;align-items:center;flex-wrap:wrap;flex:none;
padding:8px 12px;border-bottom:1px solid var(--border);background:var(--panel2);font-size:13.5px}
.batchbar button.plain,.batchbar button.danger{padding:4px 10px;font-size:13.5px}
.batchbar select{padding:4px 6px;font-size:13.5px;max-width:150px}
.msg .check{align-self:center;flex:none}
.msg a.mainlink{display:flex;gap:10px;flex:1;min-width:0}
.msg .starbtn{background:transparent;border:0;color:var(--muted);font-size:17px;
padding:2px 4px;align-self:center;flex:none;cursor:pointer}
.msg .starbtn.on{color:#d97706}
.attachlist{margin-top:18px;border-top:1px solid var(--border);padding-top:14px}
.attachlist a{display:inline-flex;gap:8px;align-items:center;background:var(--chip);
border-radius:9px;padding:8px 14px;margin:0 8px 8px 0;font-size:14px}
.attachlist a:hover{background:var(--sel)}
.flash{margin:0 0 10px;font-size:14px}
.tag{display:inline-block;background:var(--chip);color:var(--muted);font-size:11px;
border-radius:4px;padding:0 5px;margin-left:4px;vertical-align:1px}
.pager{display:flex;gap:8px;align-items:center;justify-content:center;flex:none;
padding:10px;border-top:1px solid var(--border);font-size:14px}
.empty{padding:40px 20px;text-align:center;color:var(--muted)}
/* ---- reading pane ---- */
.readpane{overflow-y:auto;padding:20px 28px;background:var(--bg)}
.readcard{background:var(--panel);border:1px solid var(--border);border-radius:14px;
box-shadow:var(--shadow);padding:22px 26px;max-width:860px;margin:0 auto}
.readcard h2{margin:0 0 14px;font-size:21px;line-height:1.4}
.toolbar{display:flex;gap:8px;flex-wrap:wrap;margin-bottom:16px}
.sendercard{display:flex;gap:12px;align-items:center;padding-bottom:14px;
border-bottom:1px solid var(--border);margin-bottom:16px}
.sendercard .avatar{width:42px;height:42px;border-radius:50%;color:#fff;flex:none;
display:flex;align-items:center;justify-content:center;font-weight:600;font-size:18px}
.bodytext{white-space:pre-wrap;word-break:break-word;line-height:1.7}
iframe.bodyhtml{width:100%;height:65vh;border:0;background:#fff;border-radius:8px}
.placeholder{height:100%;display:flex;align-items:center;justify-content:center;
color:var(--muted)}
/* ---- settings center ---- */
.subnav{background:var(--panel);border-right:1px solid var(--border);
padding:18px 12px;overflow-y:auto}
.subnav h3{margin:0 10px 12px;font-size:17px}
.subnav a.item{display:flex;align-items:center;gap:8px;padding:9px 10px;border-radius:8px}
.subnav a.item:hover{background:var(--hover)}
.subnav a.item.active{background:var(--sel);font-weight:600;color:var(--accent)}
.content{overflow-y:auto;padding:24px 28px;background:var(--bg)}
.content .inner{max-width:880px;margin:0 auto}
.content h2{margin:0 0 16px;font-size:20px}
.card{background:var(--panel);border:1px solid var(--border);border-radius:14px;
box-shadow:var(--shadow);padding:20px 24px;margin-bottom:18px}
.card h3{margin:0 0 8px}
.acctcard .head{display:flex;align-items:center;gap:10px;flex-wrap:wrap}
.acctcard .head b{font-size:16px;word-break:break-all}
.acctcard .actions{margin-left:auto;display:flex;gap:8px;flex-wrap:wrap}
.badge{background:var(--sel);color:var(--accent);font-size:12px;font-weight:600;
border-radius:6px;padding:2px 8px}
table{width:100%;border-collapse:collapse}
td,th{padding:9px 8px;border-bottom:1px solid var(--border);text-align:left;vertical-align:top}
.grid2{display:grid;grid-template-columns:1fr 1fr;gap:0 18px}
.chips{display:flex;gap:8px;flex-wrap:wrap;margin:6px 0 4px}
.chip{padding:6px 14px;border-radius:999px;background:var(--chip);cursor:pointer;
border:0;color:var(--fg);font-size:14px}
.chip.active{background:var(--accent);color:var(--accent-fg)}
details.adv{margin-top:16px;border:1px solid var(--border);border-radius:10px;
padding:12px 16px;background:var(--panel2)}
details.adv summary{cursor:pointer;font-weight:600}
.hint{background:var(--sel);border-radius:10px;padding:10px 14px;font-size:14px;margin-top:12px}
.diag{margin-top:14px}
.diag .step{display:flex;gap:10px;padding:9px 12px;border:1px solid var(--border);
border-radius:10px;margin-bottom:8px;background:var(--panel2);font-size:14px}
.diag .ms{margin-left:auto;color:var(--muted);flex:none}
.checkrow{display:flex;gap:18px;flex-wrap:wrap;margin:10px 0}
.checkrow label{display:flex;gap:6px;align-items:center}
.radiorow{display:flex;gap:18px;flex-wrap:wrap;margin:8px 0}
.radiorow label{display:flex;gap:6px;align-items:center}
.authwrap{height:100dvh;overflow-y:auto;display:flex;align-items:center;justify-content:center;padding:20px}
.authcard{background:var(--panel);border:1px solid var(--border);border-radius:16px;
box-shadow:var(--shadow);padding:36px 40px;width:340px;max-width:100%}
.authcard h2{margin:0 0 6px}.authcard input{width:100%;margin:12px 0}
.authcard button{width:100%}
/* ---- compose / drafts / sent ---- */
.shell.two{grid-template-columns:232px minmax(0,1fr)}
.composeform input[type=text],.composeform input[type=email]{width:100%}
.composeform textarea{min-height:320px;line-height:1.65}
.addrwrap{position:relative}.addrsuggest{position:absolute;left:0;right:0;top:100%;z-index:20;background:var(--panel);border:1px solid var(--border);border-radius:10px;box-shadow:var(--shadow);overflow:hidden;display:none}.addrsuggest div{padding:8px 12px;cursor:pointer}.addrsuggest div:hover{background:var(--hover)}
.condrow{display:flex;gap:8px;margin-bottom:8px}
.condrow select{flex:0 0 220px}
.condrow input{flex:1}
.portgrid{display:grid;grid-template-columns:1fr 1fr;gap:0 12px}
.infotable td:first-child{width:180px}
.restorerow button{margin-left:10px}
.aibadge{background:#7c3aed;color:#fff;font-size:12px;font-weight:600;border-radius:6px;padding:2px 8px}
.srcbadge{background:var(--chip);color:var(--muted);font-size:12px;border-radius:6px;padding:2px 8px}
/* ---- mobile topbar + drawer (desktop hidden) ---- */
.topbar,.scrim{display:none}
.batchops{display:contents}
/* ---- responsive ---- */
@media(max-width:1100px){.shell{grid-template-columns:200px 320px minmax(0,1fr)}
.shell.settings{grid-template-columns:200px 190px minmax(0,1fr)}}
@media(max-width:820px){
.shell{grid-template-columns:minmax(0,1fr);grid-template-rows:auto minmax(0,1fr)}
/* settings must also drop the desktop 3 columns (higher specificity than .shell) */
.shell.settings{grid-template-columns:minmax(0,1fr);
grid-template-rows:auto auto minmax(0,1fr)}
.shell.two{grid-template-columns:minmax(0,1fr);
grid-template-rows:auto minmax(0,1fr)}
/* one compact top bar: menu + brand + unread badge + compose */
.topbar{display:flex;align-items:center;gap:10px;flex:none;
padding:8px 12px;background:var(--panel2);border-bottom:1px solid var(--border)}
.topbar .menubtn{background:transparent;color:var(--fg);border:1px solid var(--border);
border-radius:8px;padding:5px 11px;font-size:17px;line-height:1.2;flex:none}
.topbar .brand{padding:0;font-size:18px}
.topbar .count{background:var(--badge);color:#fff;font-size:12px;border-radius:999px;
padding:0 7px;line-height:18px}
.topbar .spacer{flex:1}
.topbar .composebtn{padding:7px 14px;flex:none}
/* nav becomes a slide-in drawer */
.nav{position:fixed;top:0;bottom:0;left:0;z-index:60;width:min(300px,85vw);
transform:translateX(-105%);transition:transform .22s ease;
box-shadow:var(--shadow)}
body.drawer-open .nav{transform:none}
.scrim{display:block;position:fixed;inset:0;z-index:55;background:rgba(0,0,0,.45);
opacity:0;pointer-events:none;transition:opacity .22s ease}
body.drawer-open .scrim{opacity:1;pointer-events:auto}
.listpane{border-right:0;min-height:0}
/* compact list head so the message list gets the height */
.listhead{padding:10px 12px 8px}
.listhead h2{font-size:16px;margin:0 0 8px}
.searchrow button{padding:7px 12px;flex:none}
.filters{flex-wrap:nowrap;overflow-x:auto;margin-top:8px;padding-bottom:2px}
.filters a{white-space:nowrap;flex:none}
.filters .muted{white-space:nowrap}
/* batch ops hidden until something is selected */
.batchbar{padding:7px 12px}
.batchbar:not(.has-sel) .batchops{display:none}
.batchbar .selcount{color:var(--muted)}
.msg{padding:11px 12px}
.shell:not(.reading) .readpane{display:none}
.shell.reading .listpane{display:none}
.readpane{padding:10px}
.readcard{padding:16px}
.toolbar{position:sticky;top:-10px;background:var(--panel);padding:10px 0 8px;z-index:5}
/* settings: subnav becomes a horizontally scrolling chip row */
.subnav{display:flex;gap:6px;align-items:center;overflow-x:auto;overflow-y:hidden;
border-right:0;border-bottom:1px solid var(--border);padding:8px 10px;
background:var(--panel);scrollbar-width:none;-webkit-overflow-scrolling:touch}
.subnav::-webkit-scrollbar{display:none}
.subnav h3{display:none}
.subnav a.item{white-space:nowrap;flex:none;padding:7px 13px;border-radius:999px;
background:var(--chip);font-size:14px;min-height:36px}
.subnav a.item.active{background:var(--accent);color:var(--accent-fg)}
/* settings content: single column, full width, own scroll */
.content{padding:14px 12px 28px;min-height:0}
.content .inner{max-width:none}
.content h2{font-size:18px}
.card{padding:16px 14px;border-radius:12px}
.acctcard .actions{margin-left:0}
.grid2{grid-template-columns:1fr}
.content input[type=text],.content input[type=email],.content input[type=password],
.content input[type=number],.content input[type=search],.content select,
.content textarea{width:100%;max-width:100%}
.content button{min-height:40px}
.content table{display:block;overflow-x:auto;-webkit-overflow-scrolling:touch}
.content td,.content th{white-space:nowrap;padding:8px 10px 8px 0}
.content pre.code{max-width:100%}
input,select,textarea{font-size:16px}
/* long unbroken strings (emails/URLs/hosts) wrap instead of overflowing */
.content,.readpane{overflow-wrap:anywhere}
.sendercard>div{min-width:0}
.attachlist a{max-width:100%}
.toolbar select{max-width:52vw}
.toolbar button,.batchbar button{min-height:38px}
.diag .step>*{min-width:0}
.nav .folders a,.nav a.item{overflow-wrap:anywhere}
/* rule condition row: field select takes its own row, value+delete below */
.condrow{flex-wrap:wrap}
.condrow select{flex:1 1 100%}
.condrow input{min-width:0}
/* account advanced params: port/security columns may shrink below content */
.portgrid{grid-template-columns:minmax(0,1fr) minmax(0,1fr)}
.portgrid select,.portgrid input{min-width:0}
/* file-upload rows wrap instead of overflowing the card */
.content input[type=file]{max-width:100%}
.importrow{flex-wrap:wrap}
.restorerow{display:flex;flex-wrap:wrap;gap:10px;align-items:center}
.restorerow button{margin-left:0}
/* search/export rows: select shares the row with its button */
.content .contactsearch select,.content .exportrow select{width:auto;flex:1;min-width:0}
/* system info table wraps in place instead of scrolling sideways */
.infotable td{white-space:normal}
.infotable td:first-child{width:92px}
}
</style></head><body class="density-{{.Prefs.Density}}">
{{end}}
{{define "nav"}}
<div class="topbar">
<button type="button" class="menubtn" id="menubtn" aria-label="打开菜单" aria-expanded="false">☰</button>
<span class="brand">邮枢<small>YouShu</small></span>
<span class="count" data-unread-total{{if not .Counts.Unread}} style="display:none"{{end}}>{{.Counts.Unread}}</span>
<span class="spacer"></span>
<a href="/compose"><button type="button" class="composebtn">✎ 写信</button></a>
</div>
<div class="scrim" id="scrim"></div>
<nav class="nav" id="drawer">
<div class="navtop">
<div class="brand">邮枢<small>YouShu</small></div>
<a href="/compose" style="margin:0 2px 12px"><button type="button" style="width:100%">✎ 写信</button></a>
<a class="item {{if eq .Page "drafts"}}active{{end}}" href="/drafts">📝 草稿箱
{{if .DraftCount}}<span class="count">{{.DraftCount}}</span>{{end}}</a>
<a class="item {{if eq .Page "sent"}}active{{end}}" href="/sent">📤 已发送</a>
<a class="item {{if and (eq .View "all") (eq .AccountID 0) (ne .Page "settings")}}active{{end}}" href="/">📥 聚合收件箱
<span class="count" data-unread-total{{if not .Counts.Unread}} style="display:none"{{end}}>{{.Counts.Unread}}</span></a>
<a class="item {{if eq .View "unseen"}}active{{end}}" href="/?view=unseen">● 未读
<span class="count" data-unread-total{{if not .Counts.Unread}} style="display:none"{{end}}>{{.Counts.Unread}}</span></a>
<a class="item {{if eq .View "flagged"}}active{{end}}" href="/?view=flagged">★ 星标
{{if .Counts.Flagged}}<span class="count dim">{{.Counts.Flagged}}</span>{{end}}</a>
<a class="item {{if eq .View "attach"}}active{{end}}" href="/?view=attach">📎 有附件
{{if .Counts.Attach}}<span class="count dim">{{.Counts.Attach}}</span>{{end}}</a>
</div>
<div class="navscroll">
{{if .SavedSearches}}<h4>保存的搜索</h4>
{{range .SavedSearches}}<div class="savedrow">
<a class="item {{if eq $.Query .Query}}active{{end}}" href="/?q={{.Query | urlquery}}" title="{{.Query}}">🔍 {{.Name}}</a>
<form class="saveddel" method="post" action="/searches/delete"
 onsubmit="return confirm('删除保存的搜索「{{.Name}}」？')">
<input type="hidden" name="id" value="{{.ID}}"><button title="删除">×</button></form></div>{{end}}{{end}}
<h4>我的邮箱</h4>
{{range .Accounts}}
<div class="acctgroup{{if eq .ID $.AccountID}} expanded{{end}}" data-acct="{{.ID}}"{{if eq .ID $.AccountID}} data-selected="1"{{end}}>
<div class="acctrow">
<button type="button" class="accttoggle" aria-expanded="{{if eq .ID $.AccountID}}true{{else}}false{{end}}" aria-label="展开/收起 {{.Email}} 的文件夹" title="展开/收起文件夹">▶</button>
<a class="acct {{if and (eq .ID $.AccountID) (eq $.Folder "")}}active{{end}}" href="/?account={{.ID}}">
<span class="dot" style="background:{{avatar .Email}}"></span>{{.Email}}
{{$st := index $.SyncStatuses .ID}}<span class="syncdot {{$st.Mode}}" title="{{$st.Label}}{{if $st.Detail}}：{{$st.Detail}}{{end}}"></span>
<span class="count" data-unread-account="{{.ID}}"{{with index $.AcctUnread .ID}}{{if not .}} style="display:none"{{end}}{{else}} style="display:none"{{end}}>{{index $.AcctUnread .ID}}</span></a>
</div>
{{with index $.NavFoldersByAccount .ID}}
<div class="folders">
{{range .}}<a class="{{if and (eq .AccountID $.AccountID) (eq .Name $.Folder)}}active{{end}}"
 href="/?account={{.AccountID}}&folder={{.Name | urlquery}}">
{{if eq .SpecialUse "inbox"}}📥{{else if eq .SpecialUse "sent"}}📤{{else if eq .SpecialUse "drafts"}}📝{{else if eq .SpecialUse "trash"}}🗑{{else if eq .SpecialUse "junk"}}🚫{{else if eq .SpecialUse "archive"}}🗄{{else}}📁{{end}}
{{.Label}}{{if .Unread}}<span class="count">{{.Unread}}</span>{{end}}</a>{{end}}
</div>{{end}}
</div>
{{else}}<div class="muted" style="padding:4px 10px">还没有账号</div>{{end}}
</div>
<div class="navbottom">
<a class="item {{if eq .Page "settings"}}active{{end}}" href="/settings">⚙ 设置中心</a>
<a class="item" href="/logout">退出登录</a>
</div>
</nav>
<script>
(function(){
// Mobile drawer: ☰ opens, scrim / nav link / Esc closes.
var menuBtn=document.getElementById('menubtn');
var scrim=document.getElementById('scrim');
function setDrawer(on){
  document.body.classList.toggle('drawer-open',on);
  if(menuBtn)menuBtn.setAttribute('aria-expanded',on?'true':'false');
}
if(menuBtn)menuBtn.addEventListener('click',function(){
  setDrawer(!document.body.classList.contains('drawer-open'));
});
if(scrim)scrim.addEventListener('click',function(){setDrawer(false);});
document.querySelectorAll('#drawer a').forEach(function(a){
  a.addEventListener('click',function(){setDrawer(false);});
});
document.addEventListener('keydown',function(e){
  if(e.key==='Escape')setDrawer(false);
});
// Account folder collapse: default only the selected account is expanded
// (server-rendered); user toggles are remembered in localStorage. The
// selected account is always expanded on load.
var KEY='youshu.nav.expanded';
var saved={};
try{saved=JSON.parse(localStorage.getItem(KEY)||'{}')||{}}catch(e){}
function persist(){try{localStorage.setItem(KEY,JSON.stringify(saved))}catch(e){}}
document.querySelectorAll('.acctgroup').forEach(function(g){
  var id=g.getAttribute('data-acct');
  var btn=g.querySelector('.accttoggle');
  function apply(on){
    g.classList.toggle('expanded',on);
    if(btn)btn.setAttribute('aria-expanded',on?'true':'false');
  }
  if(g.getAttribute('data-selected')){apply(true);saved[id]=true;}
  else if(id in saved){apply(!!saved[id]);}
  if(btn)btn.addEventListener('click',function(){
    var on=!g.classList.contains('expanded');
    apply(on);saved[id]=on;persist();
  });
});
persist();
if(!window.EventSource)return;
var es=new EventSource('/events');
es.addEventListener('counts',function(e){
  try{
    var d=JSON.parse(e.data);
    document.querySelectorAll('[data-unread-total]').forEach(function(el){
      el.textContent=d.unread;el.style.display=d.unread?'':'none';});
    document.querySelectorAll('[data-unread-account]').forEach(function(el){
      var n=(d.accounts||{})[el.getAttribute('data-unread-account')]||0;
      el.textContent=n;el.style.display=n?'':'none';});
    document.title=(d.unread?'('+d.unread+') ':'')+'邮枢 YouShu';
  }catch(err){}
});
})();
</script>
{{end}}
{{define "subnav"}}
<aside class="subnav">
<h3>设置中心</h3>
<a class="item {{if eq .Section "appearance"}}active{{end}}" href="/settings">☀ 外观与阅读</a>
<a class="item {{if eq .Section "accounts"}}active{{end}}" href="/settings/accounts">✉ 邮箱与签名</a>
<a class="item {{if eq .Section "rules"}}active{{end}}" href="/settings/rules">⚖ 收信分类规则</a>
<a class="item {{if eq .Section "contacts"}}active{{end}}" href="/settings/contacts">👥 通讯录</a>
<a class="item {{if eq .Section "notify"}}active{{end}}" href="/settings/notify">🔔 提醒</a>
<a class="item {{if eq .Section "backup"}}active{{end}}" href="/settings/backup">💾 备份与恢复</a>
<a class="item {{if eq .Section "mcp"}}active{{end}}" href="/settings/mcp">✦ AI / MCP 接入</a>
<a class="item {{if eq .Section "system"}}active{{end}}" href="/settings/system">ⓘ 系统与诊断</a>
</aside>
{{end}}
{{define "flash"}}{{if .Error}}<p class="err">{{.Error}}</p>{{end}}{{if .OK}}<p class="ok">{{.OK}}</p>{{end}}{{end}}
{{define "foot"}}</body></html>{{end}}
`

const pages = `
{{define "login"}}{{template "head" .}}
<div class="authwrap"><div class="authcard">
<h2>邮枢</h2><p class="muted">人机共用的聚合邮箱</p>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post"><input type="password" name="password" placeholder="界面口令" autofocus required>
<button>登录</button></form></div></div>{{template "foot"}}{{end}}

{{define "setup"}}{{template "head" .}}
<div class="authwrap"><div class="authcard">
<h2>首次设置</h2><p class="muted">设置界面登录口令（至少 6 位）。</p>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post"><input type="password" name="password" placeholder="新口令" autofocus required>
<button>设置并进入</button></form></div></div>{{template "foot"}}{{end}}

{{define "inbox"}}{{template "head" .}}
<div class="shell{{if .M}} reading{{end}}">
{{template "nav" .}}
<section class="listpane">
<div class="listhead">
<h2>{{.Title}}</h2>
<form class="searchrow" method="get">
<input type="search" name="q" value="{{.Query}}" placeholder="搜索：关键词或 from: subject: is:unread has:attachment…">
{{if .AccountID}}<input type="hidden" name="account" value="{{.AccountID}}">{{end}}
<button>搜索</button></form>
<details class="searchhint"><summary>搜索语法</summary>
<code>from:alice</code> 发件人 · <code>to:bob</code> 收件人 · <code>subject:账单</code> 主题 ·
<code>has:attachment</code> 有附件 · <code>is:unread</code>/<code>is:read</code> 未读/已读 ·
<code>is:starred</code> 星标 · <code>before:2026-12-01</code> / <code>after:2026-12-01</code> 日期 ·
<code>account:qq.com</code> 账号 · <code>folder:inbox</code> 文件夹（inbox/sent/trash/archive…）·
<code>"完整短语"</code>。多个条件组合为「且」；搜索跨全部文件夹（不含回收站/垃圾邮件，除非用 folder: 指定）。
</details>
{{if .Query}}<form class="savesearch" method="post" action="/searches/save">
<input type="hidden" name="query" value="{{.Query}}">
<input type="text" name="name" placeholder="给这个搜索起个名，保存到左导航" required>
<button class="plain">保存搜索</button></form>{{end}}
{{if .Error}}<p class="flash err">{{.Error}}</p>{{end}}{{if .OK}}<p class="flash ok">{{.OK}}</p>{{end}}
{{if .IsTrash}}<p class="muted" style="margin:0 0 8px">回收站里的邮件可「彻底删除」（不可恢复）；普通删除只是移到回收站。</p>{{end}}
{{if .AccountIsPOP3}}<p class="muted" style="margin:0 0 8px">POP3 账号：已读 / 星标 / 移动 / 删除仅本地生效，不同步服务器。</p>{{end}}
<div class="filters">
<a href="{{.BaseURL}}view=all" class="{{if and (eq .View "all") (eq .Folder "")}}active{{end}}">全部</a>
<a href="{{.BaseURL}}view=unseen" class="{{if eq .View "unseen"}}active{{end}}">未读</a>
<a href="{{.BaseURL}}view=flagged" class="{{if eq .View "flagged"}}active{{end}}">星标</a>
<a href="{{.BaseURL}}view=attach" class="{{if eq .View "attach"}}active{{end}}">有附件</a>
<span class="muted" style="align-self:center">共 {{.Counts.Total}} 封 · 未读 {{.Counts.Unread}}</span>
</div></div>
<form method="post" action="/batch" id="batchform" style="display:contents">
<input type="hidden" name="back" value="{{.ListURL}}">
<div class="batchbar" id="batchbar">
<label style="display:flex;gap:5px;align-items:center">
<input type="checkbox" id="checkall"> 全选本页</label>
<span class="selcount" id="selcount"></span>
<span class="batchops">
<button class="plain" name="op" value="read">标已读</button>
<button class="plain" name="op" value="unread">标未读</button>
<button class="plain" name="op" value="star">★ 星标</button>
<button class="plain" name="op" value="unstar">取消星标</button>
<button class="plain" name="op" value="archive">归档</button>
{{if .IsTrash}}<button class="danger" name="op" value="purge"
 onclick="return confirm('彻底删除选中的邮件？服务器上也将永久删除，不可恢复。')">彻底删除</button>
{{else}}<button class="danger" name="op" value="delete"
 onclick="return confirm('删除选中的邮件？将移到回收站。')">删除</button>{{end}}
{{if .AccountID}}<select name="dest" title="移动到">
{{range index .FoldersByAccount .AccountID}}{{if ne .Name $.Folder}}<option value="{{.Name}}">移到：{{.Label}}</option>{{end}}{{end}}
</select><button class="plain" name="op" value="move">移动</button>{{end}}
</span>
</div>
<div class="msglist">
{{range .Messages}}
<div class="msg{{if not .Seen}} unseen{{end}}{{if and $.M (eq .ID $.M.ID)}} sel{{end}}">
<input type="checkbox" class="check msgcheck" name="ids" value="{{.ID}}">
<a class="mainlink" href="{{$.BaseURL}}view={{$.View}}&id={{.ID}}">
<span class="avatar" style="background:{{avatar (sender .FromName .FromEmail .From)}}">{{initial (sender .FromName .FromEmail .From)}}</span>
<span class="main">
<span class="row1"><span class="from">{{highlight (sender .FromName .FromEmail .From) $.HighlightTerms}}</span>
{{if .HasAttach}}<span title="附件">📎</span>{{end}}
<span class="time">{{reltime .Date}}</span></span>
<span class="subj">{{if .Subject}}{{highlight .Subject $.HighlightTerms}}{{else}}(无主题){{end}}{{if eq $.AccountID 0}}<span class="tag">{{.AccountMail}}</span>{{end}}</span>
<span class="snip">{{highlight .Snippet $.HighlightTerms}}</span>
</span></a>
<button class="starbtn{{if .Flagged}} on{{end}}" formaction="/star" name="id" value="{{.ID}}"
 title="{{if .Flagged}}取消星标{{else}}加星标{{end}}">{{if .Flagged}}★{{else}}☆{{end}}</button>
{{if not .Seen}}<span class="udot"></span>{{end}}</div>
{{else}}<div class="empty">暂无邮件。<br>先到「设置中心 → 邮箱与签名」添加邮箱，或换个筛选试试。{{if .Folder}}<br>文件夹正在后台同步，稍后刷新。{{end}}</div>{{end}}
</div>
</form>
<script>
(function(){
var bar=document.getElementById('batchbar');
var label=document.getElementById('selcount');
function refresh(){
  var n=document.querySelectorAll('.msgcheck:checked').length;
  if(bar)bar.classList.toggle('has-sel',n>0);
  if(label)label.textContent=n?('已选 '+n+' 封'):'';
}
document.getElementById('checkall').addEventListener('change',function(e){
  document.querySelectorAll('.msgcheck').forEach(function(c){c.checked=e.target.checked});
  refresh();
});
document.querySelectorAll('.msgcheck').forEach(function(c){
  c.addEventListener('change',refresh);
});
refresh();
})();
</script>
{{if or .PrevURL .NextURL}}<div class="pager">
{{if .PrevURL}}<a href="{{.PrevURL}}">← 上一页</a>{{end}}
<span class="muted">第 {{.PageNum}} 页</span>
{{if .NextURL}}<a href="{{.NextURL}}">下一页 →</a>{{end}}</div>{{end}}
</section>
<section class="readpane">
{{if .M}}
<div class="readcard">
<div class="toolbar">
<a href="{{.BaseURL}}view={{.View}}"><button class="plain" type="button">← 返回列表</button></a>
<form class="inline" method="post" action="/mark">
<input type="hidden" name="id" value="{{.M.ID}}">
<input type="hidden" name="back" value="{{.SelfURL}}">
<button class="plain" name="seen" value="{{if .M.Seen}}0{{else}}1{{end}}">{{if .M.Seen}}标为未读{{else}}标为已读{{end}}</button></form>
<a href="/compose?reply={{.M.ID}}"><button class="plain" type="button">↩ 回复</button></a>
<a href="/compose?replyall={{.M.ID}}"><button class="plain" type="button">↩↩ 回复全部</button></a>
<a href="/compose?forward={{.M.ID}}"><button class="plain" type="button">➡ 转发</button></a>
<form class="inline" method="post" action="/star">
<input type="hidden" name="id" value="{{.M.ID}}">
<input type="hidden" name="back" value="{{.SelfURL}}">
<button class="plain">{{if .M.Flagged}}★ 取消星标{{else}}☆ 加星标{{end}}</button></form>
<form class="inline" method="post" action="/organize">
<input type="hidden" name="id" value="{{.M.ID}}">
<input type="hidden" name="back" value="{{.SelfURL}}">
<button class="plain" name="op" value="archive">🗄 归档</button>
{{if .MInTrash}}<button class="danger" name="op" value="purge"
 onclick="return confirm('彻底删除这封邮件？服务器上也将永久删除，不可恢复。')">彻底删除</button>
{{else}}<button class="danger" name="op" value="delete"
 onclick="return confirm('删除这封邮件？将移到回收站（无回收站的账号为服务器标记删除并本地隐藏）。')">🗑 删除</button>{{end}}
</form>
<form class="inline" method="post" action="/organize" style="display:inline-flex;gap:6px">
<input type="hidden" name="id" value="{{.M.ID}}">
<input type="hidden" name="back" value="{{.SelfURL}}">
<select name="dest">{{range index .FoldersByAccount .M.AccountID}}{{if ne .Name $.M.Folder}}<option value="{{.Name}}">{{.Label}}</option>{{end}}{{end}}</select>
<button class="plain" name="op" value="move">移动到</button></form>
</div>
<h2>{{if .M.Subject}}{{.M.Subject}}{{else}}(无主题){{end}}</h2>
<div class="sendercard">
<span class="avatar" style="background:{{avatar (sender .M.FromName .M.FromEmail .M.From)}}">{{initial (sender .M.FromName .M.FromEmail .M.From)}}</span>
<div><div><b>{{sender .M.FromName .M.FromEmail .M.From}}</b>
{{if .M.FromEmail}}<span class="muted">&lt;{{.M.FromEmail}}&gt;</span>{{end}}</div>
<div class="muted">收件人 {{.M.To}} · {{fulldate .M.Date}} · 账号 {{.M.AccountMail}} · 文件夹 {{.MFolderLabel}}{{if .M.HasAttach}} · 📎 有附件{{end}}</div>
{{if .MIsPOP3}}<div class="muted">POP3 邮件：已读 / 星标 / 移动 / 删除仅本地，不同步服务器。</div>{{end}}</div>
</div>
{{if .M.BodyHTML}}<iframe class="bodyhtml" sandbox="" srcdoc="{{.M.BodyHTML}}"></iframe>
{{else}}<div class="bodytext">{{.M.BodyText}}</div>{{end}}
{{if .M.Attachments}}<div class="attachlist"><b>附件（{{len .M.Attachments}}）</b>
<p class="muted" style="margin:4px 0 10px">点击下载时才从邮箱服务器拉取，下载后本地缓存。</p>
{{range .M.Attachments}}<a href="/attachment?message={{$.M.ID}}&att={{.ID}}">📎 {{.Filename}}
<span class="muted">{{fileSize .Size}}</span></a>{{end}}</div>
{{else if .M.HasAttach}}<div class="attachlist"><span class="muted">附件信息同步中，刷新页面后可下载。</span></div>{{end}}
</div>
{{else}}<div class="placeholder">← 选择一封邮件阅读</div>{{end}}
</section>
</div>{{template "foot"}}{{end}}

{{define "settings_appearance"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>外观与阅读</h2>
{{template "flash" .}}
<div class="card">
<form method="post" action="/settings/appearance">
<label class="f"><b>主题</b></label>
<div class="radiorow">
<label><input type="radio" name="theme" value="auto" {{if eq .Prefs.Theme "auto"}}checked{{end}}> 跟随系统</label>
<label><input type="radio" name="theme" value="light" {{if eq .Prefs.Theme "light"}}checked{{end}}> 浅色</label>
<label><input type="radio" name="theme" value="dark" {{if eq .Prefs.Theme "dark"}}checked{{end}}> 深色</label>
</div>
<label class="f"><b>邮件列表密度</b></label>
<div class="radiorow">
<label><input type="radio" name="density" value="comfortable" {{if eq .Prefs.Density "comfortable"}}checked{{end}}> 舒适（显示摘要）</label>
<label><input type="radio" name="density" value="compact" {{if eq .Prefs.Density "compact"}}checked{{end}}> 紧凑</label>
</div>
<label class="f"><b>阅读</b></label>
<div class="checkrow">
<label><input type="checkbox" name="auto_mark_read" value="1" {{if .Prefs.AutoMarkRead}}checked{{end}}>
打开邮件自动标为已读（同步回邮箱服务器）</label>
</div>
<label class="f"><b>每页邮件条数</b></label>
<select name="page_size">
<option value="20" {{if eq .Prefs.PageSize 20}}selected{{end}}>20 条</option>
<option value="50" {{if eq .Prefs.PageSize 50}}selected{{end}}>50 条</option>
<option value="100" {{if eq .Prefs.PageSize 100}}selected{{end}}>100 条</option>
</select>
<p style="margin-top:20px"><button>保存设置</button></p>
</form>
</div>
</div></main></div>{{template "foot"}}{{end}}

{{define "settings_accounts"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>邮箱账号与独立签名
<a href="/settings/accounts/edit" style="float:right"><button type="button">+ 添加邮箱</button></a></h2>
{{template "flash" .}}
{{range .Accounts}}
<div class="card acctcard">
<div class="head">
<b>{{.Email}}</b><span class="badge">{{if eq .Protocol "pop3"}}POP3{{else}}IMAP{{end}}</span>
<span class="muted">{{providerName .Provider}}{{if .DisplayName}} · 发件人「{{.DisplayName}}」{{end}}</span>
<span class="actions">
<form class="inline" method="post" action="/settings/accounts/sync">
<input type="hidden" name="id" value="{{.ID}}"><button class="plain">同步</button></form>
<a href="/settings/accounts/edit?id={{.ID}}"><button class="plain" type="button">编辑</button></a>
<form class="inline" method="post" action="/settings/accounts/delete"
 onsubmit="return confirm('删除该账号及其本地邮件？服务器上的邮件不受影响。')">
<input type="hidden" name="id" value="{{.ID}}"><button class="danger">删除</button></form>
</span></div>
{{$st := index $.SyncStatuses .ID}}
<p class="muted" style="margin:8px 0 0"><span class="syncdot inline {{$st.Mode}}"></span>{{$st.Label}}{{if $st.Detail}}（{{$st.Detail}}）{{end}}
· 上次同步：{{if .LastSyncAt}}{{date .LastSyncAt}}{{else}}尚未同步{{end}}
· {{intervalLabel .SyncIntervalMin}}轮询 · 历史范围 {{historyLabel .HistoryRange}}
{{if .LastNewMailAt}}· 最近新邮件 {{date .LastNewMailAt}}{{end}}</p>
{{if eq .Protocol "pop3"}}<p class="muted" style="margin:6px 0 0">POP3 收信：已读 / 星标 / 移动 / 删除仅本地生效，不同步服务器；发信仍走 SMTP。
服务器原件策略：{{if eq .POP3DeletePolicy "after_download"}}<span class="err">下载后删除服务器原件</span>{{else}}保留（只读安全模式）{{end}}。</p>{{end}}
{{if .LastError}}<p class="err" style="margin:6px 0 0">⚠ {{.LastError}}</p>{{end}}
<form method="post" action="/settings/accounts/signature" style="margin-top:14px">
<input type="hidden" name="id" value="{{.ID}}">
<label class="f">专属发件签名与默认密送（BCC）</label>
<textarea name="signature" rows="3" placeholder="发件签名，例如：此致敬礼，张三">{{.Signature}}</textarea>
<div style="display:flex;gap:10px;margin-top:10px;flex-wrap:wrap">
<input type="text" name="default_bcc" value="{{.DefaultBCC}}" style="flex:1;min-width:220px"
 placeholder="此账号专属默认密送邮箱（留空则不密送，多个以逗号分隔）">
<button class="plain">保存账号设置</button></div>
</form>
</div>
{{else}}<div class="card"><p class="muted">还没有账号，点右上角「添加邮箱」开始。</p></div>{{end}}
</div></main></div>{{template "foot"}}{{end}}

{{define "account_form"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>{{if .Form.ID}}编辑邮箱账号{{else}}添加邮箱账号{{end}}</h2>
<p class="muted">输入邮箱地址自动匹配服务商参数，保存前会先验证登录；支持连接分步诊断。</p>
{{template "flash" .}}
<div class="card">
<form method="post" action="/settings/accounts/save" id="acctform">
<input type="hidden" name="id" value="{{.Form.ID}}">
<label class="f">常用服务商</label>
<div class="chips" id="providerchips">
{{range .Providers}}<button type="button" class="chip{{if eq .ID $.Form.Provider}} active{{end}}"
 data-provider="{{.ID}}" data-imap-host="{{.IMAPHost}}" data-imap-port="{{.IMAPPort}}"
 data-pop3-host="{{.POP3Host}}" data-pop3-port="{{.POP3Port}}"
 data-smtp-host="{{.SMTPHost}}" data-smtp-port="{{.SMTPPort}}" data-hint="{{.AuthHint}}">{{.Name}}</button>{{end}}
</div>
<label class="f">邮箱地址</label>
<input type="email" name="email" id="f-email" value="{{.Form.Email}}" required style="width:100%"
 placeholder="you@example.com" autocomplete="off">
<div class="grid2">
<div><label class="f">服务商</label>
<select name="provider" id="f-provider" style="width:100%">
{{range .Providers}}<option value="{{.ID}}" {{if eq .ID $.Form.Provider}}selected{{end}}>{{.Name}}</option>{{end}}
</select></div>
<div><label class="f">显示名称（发件人名）</label>
<input type="text" name="display_name" value="{{.Form.DisplayName}}" style="width:100%" placeholder="例如：张三"></div>
</div>
<div class="hint" id="authhint">如何获取授权码 / 专用密码：{{providerHint .Form.Provider}}</div>
<label class="f">授权码 / 密码{{if .Form.ID}}（留空则保持不变）{{end}}</label>
<input type="password" name="auth_code" id="f-auth" style="width:100%" autocomplete="new-password"
 placeholder="{{if .Form.ID}}••••••••（留空保持不变）{{else}}授权码 / 应用专用密码（不是登录密码）{{end}}"
 {{if not .Form.ID}}required{{end}}>
<p class="muted">授权码加密存储（AES-256-GCM），不明文落盘。</p>
<div class="grid2">
<div><label class="f">收信协议</label>
<select name="protocol" id="f-protocol" style="width:100%">
<option value="imap" {{if eq .Form.Protocol "imap"}}selected{{end}}>IMAP（多端同步文件夹 + 实时监听，推荐）</option>
<option value="pop3" {{if eq .Form.Protocol "pop3"}}selected{{end}}>POP3（仅收件箱，整理仅本地）</option>
</select></div>
<div><label class="f">轮询同步间隔</label>
<select name="sync_interval_min" style="width:100%">
<option value="1" {{if eq .Form.SyncIntervalMin 1}}selected{{end}}>每 1 分钟</option>
<option value="5" {{if eq .Form.SyncIntervalMin 5}}selected{{end}}>每 5 分钟</option>
<option value="15" {{if eq .Form.SyncIntervalMin 15}}selected{{end}}>每 15 分钟</option>
<option value="30" {{if eq .Form.SyncIntervalMin 30}}selected{{end}}>每 30 分钟</option>
</select></div>
</div>
<label class="f">收信历史范围</label>
<select name="history_range">
<option value="all" {{if eq .Form.HistoryRange "all"}}selected{{end}}>全部历史</option>
<option value="90d" {{if eq .Form.HistoryRange "90d"}}selected{{end}}>最近 90 天</option>
<option value="30d" {{if eq .Form.HistoryRange "30d"}}selected{{end}}>最近 30 天</option>
<option value="new" {{if eq .Form.HistoryRange "new"}}selected{{end}}>仅新邮件</option>
</select>
<p class="muted">范围以添加账号的时间为基准；添加之后的新邮件始终同步。{{if .Form.ID}}<b>扩大范围</b>（如 30 天 → 全部）保存后会在下次同步补拉更早的历史邮件，已同步的不重复下载，补拉的旧邮件不触发新邮件提醒。
<b>缩小范围</b>不会删除已同步到本地的邮件（服务器上的更不会动），只影响今后是否补拉更早的历史。{{end}}</p>
<div id="idle-row">
<div class="checkrow"><label>
<input type="checkbox" name="idle_enabled" value="1" {{if .Form.IdleEnabled}}checked{{end}}>
IMAP IDLE 实时监听（新邮件立即同步；服务器不支持时自动回退轮询。关闭后仅按间隔轮询）</label></div>
</div>
<div id="pop3-row">
<div class="hint">POP3 收信说明：只有收件箱，没有服务器文件夹；已读 / 星标 / 移动 / 删除 / 归档<b>仅本地生效</b>，不同步回服务器，
其他客户端看不到这些整理。发信仍走 SMTP。默认<b>不删除服务器原件</b>（只读安全模式）。</div>
<label class="f">服务器原件策略</label>
<select name="pop3_delete_policy" id="f-pop3-delete" style="width:100%">
<option value="never" {{if eq .Form.POP3DeletePolicy "never"}}selected{{end}}>保留服务器原件（推荐，只读安全）</option>
<option value="after_download" {{if eq .Form.POP3DeletePolicy "after_download"}}selected{{end}}>下载成功后删除服务器原件（危险）</option>
</select>
<p class="err" id="pop3-delete-warn" style="display:none">⚠ 危险：每封邮件下载并存入本地后将从服务器删除，
网页版和其他客户端将再也看不到；本地数据丢失即永久丢失。仅在你明确需要时开启。</p>
</div>
<details class="adv">
<summary>高级服务器参数</summary>
<div class="grid2">
<div><label class="f">收信主机（IMAP）</label>
<input type="text" name="imap_host" id="f-imap-host" value="{{.Form.IMAPHost}}" style="width:100%"></div>
<div class="portgrid">
<div><label class="f">端口</label>
<input type="number" name="imap_port" id="f-imap-port" value="{{.Form.IMAPPort}}" style="width:100%"></div>
<div><label class="f">加密</label>
<select name="imap_security" style="width:100%">
<option value="ssl" {{if eq .Form.IMAPSecurity "ssl"}}selected{{end}}>SSL/TLS</option>
<option value="starttls" disabled>STARTTLS（即将支持）</option>
<option value="none" disabled>无加密（不建议）</option>
</select></div></div>
<div><label class="f">收信主机（POP3）</label>
<input type="text" name="pop3_host" id="f-pop3-host" value="{{.Form.POP3Host}}" style="width:100%"></div>
<div class="portgrid">
<div><label class="f">端口</label>
<input type="number" name="pop3_port" id="f-pop3-port" value="{{.Form.POP3Port}}" style="width:100%"></div>
<div><label class="f">加密</label>
<select name="pop3_security" style="width:100%">
<option value="ssl" {{if eq .Form.POP3Security "ssl"}}selected{{end}}>SSL/TLS（995）</option>
<option value="starttls" {{if eq .Form.POP3Security "starttls"}}selected{{end}}>STARTTLS</option>
<option value="none" {{if eq .Form.POP3Security "none"}}selected{{end}}>无加密（不建议）</option>
</select></div></div>
<div><label class="f">SMTP 主机（发信）</label>
<input type="text" name="smtp_host" id="f-smtp-host" value="{{.Form.SMTPHost}}" style="width:100%"></div>
<div class="portgrid">
<div><label class="f">端口</label>
<input type="number" name="smtp_port" id="f-smtp-port" value="{{.Form.SMTPPort}}" style="width:100%"></div>
<div><label class="f">加密</label>
<select name="smtp_security" style="width:100%">
<option value="ssl" {{if eq .Form.SMTPSecurity "ssl"}}selected{{end}}>SSL/TLS</option>
<option value="starttls" {{if eq .Form.SMTPSecurity "starttls"}}selected{{end}}>STARTTLS</option>
<option value="none" {{if eq .Form.SMTPSecurity "none"}}selected{{end}}>无加密</option>
</select></div></div>
</div>
</details>
<div id="diagresult" class="diag"></div>
<p style="display:flex;gap:10px;margin-top:20px;flex-wrap:wrap">
<button type="button" class="plain" id="diagbtn">🔍 连接诊断</button>
<span style="flex:1"></span>
<a href="/settings/accounts"><button type="button" class="plain">取消</button></a>
<button>{{if .Form.ID}}保存修改{{else}}添加并同步{{end}}</button>
</p>
</form>
</div>
</div></main></div>
<script>
(function(){
var chips=document.querySelectorAll('#providerchips .chip');
var sel=document.getElementById('f-provider');
function apply(chip){
  chips.forEach(function(c){c.classList.toggle('active',c===chip)});
  sel.value=chip.dataset.provider;
  if(chip.dataset.imapHost){document.getElementById('f-imap-host').value=chip.dataset.imapHost;
    document.getElementById('f-imap-port').value=chip.dataset.imapPort;}
  if(chip.dataset.pop3Host){document.getElementById('f-pop3-host').value=chip.dataset.pop3Host;
    document.getElementById('f-pop3-port').value=chip.dataset.pop3Port;}
  if(chip.dataset.smtpHost){document.getElementById('f-smtp-host').value=chip.dataset.smtpHost;
    document.getElementById('f-smtp-port').value=chip.dataset.smtpPort;}
  document.getElementById('authhint').textContent='如何获取授权码 / 专用密码：'+chip.dataset.hint;
}
chips.forEach(function(c){c.addEventListener('click',function(){apply(c)})});
sel.addEventListener('change',function(){
  chips.forEach(function(c){if(c.dataset.provider===sel.value)apply(c)});
});
var domainMap={'qq.com':'qq','foxmail.com':'qq','163.com':'163','126.com':'163',
'yeah.net':'163','gmail.com':'gmail','googlemail.com':'gmail','189.cn':'telecom'};
document.getElementById('f-email').addEventListener('change',function(e){
  var d=e.target.value.split('@')[1];
  if(d&&domainMap[d.toLowerCase()]){
    chips.forEach(function(c){if(c.dataset.provider===domainMap[d.toLowerCase()])apply(c)});
  }
});
var proto=document.getElementById('f-protocol');
function syncProtocol(){
  var pop3=proto.value==='pop3';
  document.getElementById('idle-row').style.display=pop3?'none':'';
  document.getElementById('pop3-row').style.display=pop3?'':'none';
}
proto.addEventListener('change',syncProtocol);syncProtocol();
var delSel=document.getElementById('f-pop3-delete');
function syncDeleteWarn(){
  document.getElementById('pop3-delete-warn').style.display=
    delSel.value==='after_download'?'':'none';
}
delSel.addEventListener('change',syncDeleteWarn);syncDeleteWarn();
document.getElementById('diagbtn').addEventListener('click',function(){
  var btn=this,box=document.getElementById('diagresult');
  btn.disabled=true;btn.textContent='诊断中…';
  box.innerHTML='<p class="muted">正在分步诊断（DNS → TLS 握手与 greeting → 认证）…</p>';
  fetch('/settings/accounts/diagnose',{method:'POST',
    body:new URLSearchParams(new FormData(document.getElementById('acctform')))})
  .then(function(r){return r.json()})
  .then(function(data){
    box.innerHTML=data.steps.map(function(s){
      var icon=s.ok?'✅':'❌';
      if(s.name==='auth'&&!s.ok&&s.detail.indexOf('跳过')>=0)icon='⏭';
      return '<div class="step"><span>'+icon+'</span><span><b>'+s.label+'</b><br>'+
        '<span class="muted"></span></span><span class="ms">'+s.millis+' ms</span></div>';
    }).join('');
    var details=box.querySelectorAll('.step .muted');
    data.steps.forEach(function(s,i){details[i].textContent=s.detail});
  })
  .catch(function(err){box.innerHTML='<p class="err">诊断请求失败：'+err+'</p>'})
  .finally(function(){btn.disabled=false;btn.textContent='🔍 连接诊断'});
});
})();
</script>
{{template "foot"}}{{end}}

{{define "settings_notify"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>新邮件提醒</h2>
{{template "flash" .}}
<div class="card">
<h3>Webhook</h3>
<p class="muted">有新邮件到达收件箱时（IMAP IDLE 实时或轮询同步发现），向你配置的地址
POST 一条 JSON（含账号、发件人、主题、摘要、时间）。可接自建服务、自动化平台或消息机器人；
邮枢不绑定任何推送服务与网络拓扑。失败自动重试有限次（1s / 3s / 9s）。
首次添加账号的历史邮件导入不会触发提醒。</p>
<form method="post" action="/settings/notify/save">
<div class="checkrow"><label>
<input type="checkbox" name="webhook_enabled" value="1" {{if .Notify.Enabled}}checked{{end}}>
启用 Webhook {{if .Notify.Enabled}}<span class="ok">● 已启用</span>{{else}}<span class="muted">● 未启用</span>{{end}}
</label></div>
<label class="f">Webhook URL</label>
<input type="text" name="webhook_url" value="{{.Notify.URL}}" style="width:100%"
 placeholder="https://example.com/youshu-hook" autocomplete="off">
<label class="f">自定义请求头（每行一条「名称: 值」，可选）</label>
<textarea name="webhook_headers" rows="3" placeholder="Authorization: Bearer …">{{.Notify.Headers}}</textarea>
<p class="muted">请求头保存在本地数据库中（明文），请只填该 Webhook 需要的凭据。</p>
<label class="f">基础过滤</label>
<div class="grid2">
<div><label class="f">关键词（逗号分隔，任一命中主题/摘要/发件人）</label>
<input type="text" name="keywords" value="{{.NotifyKeywords}}" style="width:100%"
 placeholder="例如：验证码, 账单, 会议"></div>
<div><label class="f">发件人白名单（逗号分隔，地址或域名片段）</label>
<input type="text" name="senders" value="{{.NotifySenders}}" style="width:100%"
 placeholder="例如：boss@company.com, bank.com"></div>
</div>
<p class="muted">两者都留空 = 所有新邮件都通知；都填写时须同时满足（白名单且含关键词）。</p>
<p style="display:flex;gap:10px;margin-top:18px;flex-wrap:wrap">
<button>保存提醒设置</button>
<button class="plain" formaction="/settings/notify/test">发送测试通知</button>
<span class="muted" style="align-self:center">测试使用当前表单内容（可先不保存）。</span></p>
</form>
{{if .WebhookLastState}}<p class="muted" style="margin-top:14px">最近投递：{{.WebhookLastState}}{{if .WebhookLastAt}} · {{date .WebhookLastAt}}{{end}}</p>{{end}}
</div>
<div class="card">
<h3>Payload 示例</h3>
<pre class="code">{
  "event": "new_mail",
  "account": {"id": 1, "email": "you@qq.com", "protocol": "imap"},
  "count": 1,
  "messages": [{
    "id": 123, "folder": "INBOX",
    "from": "张三 &lt;zhangsan@example.com&gt;",
    "from_name": "张三", "from_email": "zhangsan@example.com",
    "subject": "会议通知", "snippet": "明天下午三点…",
    "date": "2026-12-15T10:00:00+08:00", "seen": false
  }],
  "received_at": "2026-12-15T10:00:05+08:00"
}</pre>
<p class="muted">界面内未读徽标通过 SSE 实时刷新，无需配置；手机推送不在本版范围，
可由 Webhook 接收端自行转发。</p>
</div>
</div></main></div>{{template "foot"}}{{end}}

{{define "settings_mcp"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>AI / MCP 接入</h2>
{{template "flash" .}}
<div class="card">
<h3>MCP 服务（Streamable HTTP）</h3>
<p class="muted">邮枢的 MCP 与界面共用同一端口，端点为 <code>/mcp</code>
（例如 <code>http://&lt;NAS_IP&gt;:18787/mcp</code>），无需额外映射独立端口。
客户端请求须携带 Bearer Token；关闭后所有 Token 立即失效（重新开启恢复）。</p>
<form method="post" action="/settings/mcp/enabled">
<div class="checkrow"><label>
<input type="checkbox" name="mcp_enabled" value="1" {{if .MCPEnabled}}checked{{end}}>
启用 MCP 服务 {{if .MCPEnabled}}<span class="ok">● 运行中</span>{{else}}<span class="err">● 已关闭</span>{{end}}
</label></div>
<button class="plain">保存</button>
</form>
</div>
<div class="card">
<h3>访问 Token 与权限控制</h3>
<p class="muted">为每个 AI 客户端单独生成 Token，按需勾选权限；Token 只存哈希，
生成后仅显示一次。给 AI 的权限越小越安全，防提示词注入越权。</p>
{{if .NewToken}}
<div class="hint">
<p style="margin:0 0 8px"><b>请立即复制保存（仅显示一次）：</b><code>{{.NewToken}}</code></p>
<pre class="code" id="clientjson">{{.ClientJSON}}</pre>
<button type="button" class="plain" id="copyjson">复制客户端 JSON 配置</button>
<span class="muted">把 &lt;NAS_IP&gt; 换成你的 NAS 地址。</span>
</div>
<script>
document.getElementById('copyjson').addEventListener('click',function(){
  var t=document.getElementById('clientjson').textContent;
  if(navigator.clipboard){navigator.clipboard.writeText(t).then(function(){alert('已复制')})}
  else{prompt('复制以下配置',t)}
});
</script>
{{end}}
<form method="post" action="/settings/token" style="margin-top:14px">
<input type="text" name="name" placeholder="Token 名称，例如 Muse / Cursor" required style="width:100%">
<div class="checkrow">
<label><input type="checkbox" name="perm_mail_read" value="1" checked> 查/读邮件（mail:read）</label>
<label><input type="checkbox" name="perm_mail_organize" value="1" checked> 整理标记（mail:organize）</label>
<label><input type="checkbox" name="perm_mail_send" value="1"> 直接发信（高危 mail:send）</label>
<label><input type="checkbox" name="perm_mail_purge" value="1"> 彻底删除（高危 mail:purge，不可恢复）</label>
<label><input type="checkbox" name="perm_contacts_read" value="1"> 读通讯录（contacts:read）</label>
</div>
<button style="width:100%">生成 Token</button>
</form>
</div>
{{range .Tokens}}
<div class="card" style="display:flex;align-items:center;gap:12px;flex-wrap:wrap">
<div style="flex:1;min-width:220px"><b>{{.Name}}</b>
<div class="muted">权限：{{range $i,$p := .Permissions}}{{if $i}}、{{end}}{{permLabel $p}}（{{$p}}）{{end}}
· 创建 {{date .CreatedAt}} · 最近使用：{{if .LastUsedAt}}{{date .LastUsedAt}}{{else}}未使用{{end}}</div></div>
<form class="inline" method="post" action="/settings/token/delete"
 onsubmit="return confirm('吊销该 Token？使用它的客户端将立即失去访问。')">
<input type="hidden" name="id" value="{{.ID}}"><button class="danger">吊销</button></form>
</div>
{{else}}<div class="card"><p class="muted">暂无 Token。</p></div>{{end}}
</div></main></div>{{template "foot"}}{{end}}

{{define "settings_system"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>系统与诊断</h2>
{{template "flash" .}}
<div class="card">
<h3>运行信息</h3>
<table class="infotable">
<tr><td class="muted">邮枢版本</td><td>{{.Version}}</td></tr>
<tr><td class="muted">数据目录</td><td><code>{{.DataDir}}</code></td></tr>
<tr><td class="muted">数据库大小</td><td>{{.DBSize}}（schema v{{.SchemaVersion}}）</td></tr>
<tr><td class="muted">账号 / 邮件</td><td>{{len .Accounts}} 个账号 · 共 {{.Counts.Total}} 封 · 未读 {{.Counts.Unread}} · 星标 {{.Counts.Flagged}} · 有附件 {{.Counts.Attach}}</td></tr>
</table>
<form method="post" action="/settings/system/sync-all" style="margin-top:16px">
<button>立即同步全部账号</button>
<span class="muted">后台执行，稍后刷新查看各账号状态。</span></form>
</div>
<div class="card">
<h3>各账号同步状态</h3>
<table><tr><th>账号</th><th>模式</th><th>上次同步</th><th>最近新邮件</th><th>间隔</th><th>状态</th><th></th></tr>
{{range .Accounts}}{{$st := index $.SyncStatuses .ID}}<tr>
<td>{{.Email}}<div class="muted">{{if eq .Protocol "pop3"}}POP3 {{.POP3Host}}:{{.POP3Port}}{{else}}IMAP {{.IMAPHost}}:{{.IMAPPort}}{{end}}</div></td>
<td><span class="syncdot inline {{$st.Mode}}"></span>{{$st.Label}}
{{if $st.Detail}}<div class="muted">{{$st.Detail}}</div>{{end}}</td>
<td class="muted">{{if .LastSyncAt}}{{date .LastSyncAt}}{{else}}尚未同步{{end}}</td>
<td class="muted">{{if .LastNewMailAt}}{{date .LastNewMailAt}}{{else}}—{{end}}</td>
<td class="muted">{{intervalLabel .SyncIntervalMin}}</td>
<td>{{if .LastError}}<span class="err">⚠ {{.LastError}}</span>{{else}}<span class="ok">正常</span>{{end}}</td>
<td><form class="inline" method="post" action="/settings/accounts/sync">
<input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="back" value="/settings/system">
<button class="plain">同步</button></form></td></tr>
{{else}}<tr><td colspan="7" class="muted">还没有账号。</td></tr>{{end}}
</table>
</div>
</div></main></div>{{template "foot"}}{{end}}

{{define "settings_rules"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>收信分类规则</h2>
{{template "flash" .}}
<p class="muted">规则按顺序对<b>新到达收件箱的邮件</b>自动执行（同步入库后、提醒发出前），
不会回溯历史邮件；想处理已有邮件，用每条规则的「对现有邮件执行」。
移动/归档/删除是终局动作：命中后该邮件不再被后面的规则处理。
执行失败会记录在下方，不影响同步。</p>
<div class="card">
<h3>预置模板（一键添加，可再编辑）</h3>
{{range .Templates}}
<div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap;padding:8px 0;border-bottom:1px solid var(--border)">
<div style="flex:1;min-width:220px"><b>{{.Name}}</b><div class="muted">{{.Desc}}</div></div>
<form class="inline" method="post" action="/settings/rules/template">
<input type="hidden" name="key" value="{{.Key}}"><button class="plain">添加</button></form>
</div>
{{end}}
<p style="margin-top:16px"><a href="/settings/rules/edit"><button type="button">＋ 新建规则</button></a></p>
</div>
{{range .Rules}}
<div class="card acctcard">
<div class="head"><b>{{.Name}}</b>
{{if .Enabled}}<span class="badge">已启用</span>{{else}}<span class="srcbadge">已停用</span>{{end}}
<div class="actions">
<form class="inline" method="post" action="/settings/rules/move"><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="dir" value="-1"><button class="plain" title="上移（先执行）">↑</button></form>
<form class="inline" method="post" action="/settings/rules/move"><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="dir" value="1"><button class="plain" title="下移">↓</button></form>
<form class="inline" method="post" action="/settings/rules/toggle"><input type="hidden" name="id" value="{{.ID}}"><button class="plain">{{if .Enabled}}停用{{else}}启用{{end}}</button></form>
<a href="/settings/rules/edit?id={{.ID}}"><button type="button" class="plain">编辑</button></a>
<form class="inline" method="post" action="/settings/rules/apply"
 onsubmit="return confirm('对现有邮件执行规则「{{.Name}}」？\n范围：收件箱最近 {{$.ManualLimit}} 封（规则限定了账号时只扫该账号）。\n移动/归档/删除会真实同步回服务器，请确认。')">
<input type="hidden" name="id" value="{{.ID}}"><button class="plain">对现有邮件执行</button></form>
<form class="inline" method="post" action="/settings/rules/delete"
 onsubmit="return confirm('删除规则「{{.Name}}」？已分类的邮件不受影响。')">
<input type="hidden" name="id" value="{{.ID}}"><button class="danger">删除</button></form>
</div></div>
<p style="margin:10px 0 4px">{{ruleSummary .}}</p>
<p class="muted" style="margin:0">命中 {{.HitCount}} 封{{if .LastHitAt}} · 最近命中 {{date .LastHitAt}}{{end}}</p>
</div>
{{else}}<div class="card"><p class="muted">暂无规则。可以从上面的模板一键添加，或新建一条。</p></div>{{end}}
{{if .RuleLogs}}
<div class="card">
<h3>最近执行失败</h3>
<table><tr><th>时间</th><th>规则</th><th>动作</th><th>邮件 ID</th><th>错误</th></tr>
{{range .RuleLogs}}<tr><td class="muted">{{date .CreatedAt}}</td><td>{{.RuleName}}</td>
<td>{{.Action}}</td><td class="muted">{{.MessageID}}</td><td class="err">{{.Error}}</td></tr>{{end}}
</table>
</div>
{{end}}
</div></main></div>{{template "foot"}}{{end}}

{{define "rule_form"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>{{if .Form.ID}}编辑规则{{else}}新建规则{{end}}</h2>
{{template "flash" .}}
<div class="card">
<form method="post" action="/settings/rules/save" id="ruleform">
<input type="hidden" name="id" value="{{.Form.ID}}">
<label class="f">规则名称</label>
<input type="text" name="name" value="{{.Form.Name}}" style="width:100%" required placeholder="例如：推广邮件自动已读">
<div class="checkrow"><label><input type="checkbox" name="enabled" value="1" {{if .Form.Enabled}}checked{{end}}> 启用</label></div>
<label class="f">条件组合</label>
<div class="radiorow">
<label><input type="radio" name="match_mode" value="all" {{if ne .Form.MatchMode "any"}}checked{{end}}> 全部满足（AND）</label>
<label><input type="radio" name="match_mode" value="any" {{if eq .Form.MatchMode "any"}}checked{{end}}> 任一满足（OR）</label>
</div>
<label class="f">条件（匹配不区分大小写；收件账号填账号 ID 见下方列表，附件填 1=有 / 0=无）</label>
<div id="conds">
{{range .Form.Conditions}}
<div class="condrow">
<select name="cond_field">
{{$cur := .Field}}{{range condFields}}<option value="{{.Value}}" {{if eq .Value $cur}}selected{{end}}>{{.Label}}</option>{{end}}
</select>
<input type="text" name="cond_value" value="{{.Value}}" placeholder="值">
<button type="button" class="plain cond-del">✕</button>
</div>
{{end}}
</div>
<button type="button" class="plain" id="cond-add">＋ 添加条件</button>
<p class="muted">账号 ID：{{range .Accounts}}{{.ID}}={{.Email}}　{{else}}（暂无账号）{{end}}</p>
<label class="f">动作</label>
<div class="checkrow">
<label><input type="checkbox" name="act_mark_read" value="1" {{if .Form.MarkRead}}checked{{end}}> 标已读</label>
<label><input type="checkbox" name="act_star" value="1" {{if .Form.Star}}checked{{end}}> 星标</label>
<label><input type="checkbox" name="act_skip_notify" value="1" {{if .Form.SkipNotify}}checked{{end}}> 跳过提醒（不发 Webhook/徽标事件）</label>
</div>
<div class="radiorow">
<label><input type="radio" name="terminal" value="" {{if eq .Form.Terminal ""}}checked{{end}}> 不移动</label>
<label><input type="radio" name="terminal" value="move" {{if eq .Form.Terminal "move"}}checked{{end}}> 移动到文件夹</label>
<label><input type="radio" name="terminal" value="archive" {{if eq .Form.Terminal "archive"}}checked{{end}}> 归档</label>
<label><input type="radio" name="terminal" value="delete" {{if eq .Form.Terminal "delete"}}checked{{end}}> 删除到回收站</label>
</div>
<label class="f">移动目标文件夹（选「移动」时填：文件夹名，或 archive/trash/junk 等关键词；POP3 账号仅本地移动）</label>
<input type="text" name="move_folder" value="{{.Form.MoveFolder}}" style="width:100%" placeholder="例如：账单 或 archive">
<p style="display:flex;gap:10px;margin-top:20px">
<button>保存规则</button>
<a href="/settings/rules"><button type="button" class="plain">返回</button></a>
</p>
</form>
</div>
</div></main></div>
<script>
(function(){
var box=document.getElementById('conds');
document.getElementById('cond-add').addEventListener('click',function(){
  var row=box.querySelector('.condrow').cloneNode(true);
  row.querySelector('input').value='';
  box.appendChild(row);
});
box.addEventListener('click',function(ev){
  if(ev.target.classList.contains('cond-del')&&box.children.length>1){
    ev.target.parentElement.remove();
  }
});
})();
</script>
{{template "foot"}}{{end}}

{{define "settings_contacts"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>通讯录</h2>
{{template "flash" .}}
<div class="card">
<h3>{{if .Form.ID}}编辑联系人{{else}}添加联系人{{end}}</h3>
<form method="post" action="/settings/contacts/save">
<input type="hidden" name="id" value="{{.Form.ID}}">
<div class="grid2">
<div><label class="f">姓名</label><input type="text" name="name" value="{{.Form.Name}}" style="width:100%"></div>
<div><label class="f">邮箱</label><input type="email" name="email" value="{{.Form.Email}}" style="width:100%" required></div>
<div><label class="f">分组</label><input type="text" name="group" value="{{.Form.Group}}" style="width:100%" placeholder="例如：同事 / 家人" list="contact-groups">
<datalist id="contact-groups">{{range .Groups}}<option value="{{.}}">{{end}}</datalist></div>
<div><label class="f">备注</label><input type="text" name="note" value="{{.Form.Note}}" style="width:100%"></div>
</div>
<p style="display:flex;gap:10px;margin-top:16px">
<button>保存联系人</button>
{{if .Form.ID}}<a href="/settings/contacts"><button type="button" class="plain">取消编辑</button></a>{{end}}
</p>
</form>
</div>
<div class="card">
<h3>从历史邮件提取 / CSV 导入导出</h3>
<p class="muted">提取会扫描全部历史邮件的发件人/收件人，按往来频次取前 100 位加入通讯录
（自己的邮箱自动排除；已存在的只更新频次，不覆盖备注/分组）。
CSV 格式：表头 name,email,note,group（中文表头 姓名/邮箱/备注/分组 也可以），
导入时已存在的邮箱按文件内容更新。</p>
<div style="display:flex;gap:10px;flex-wrap:wrap;align-items:center">
<form class="inline" method="post" action="/settings/contacts/extract"><button class="plain">从历史邮件一键提取</button></form>
<a href="/settings/contacts/export"><button type="button" class="plain">导出 CSV</button></a>
<form class="inline importrow" method="post" action="/settings/contacts/import" enctype="multipart/form-data" style="display:flex;gap:8px;align-items:center">
<input type="file" name="csv" accept=".csv,text/csv" required><button class="plain">导入 CSV</button></form>
</div>
</div>
<div class="card">
<form method="get" class="contactsearch" style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:12px">
<input type="search" name="q" value="{{.Query}}" placeholder="搜索姓名 / 邮箱 / 备注 / 分组" style="flex:1;min-width:200px">
<select name="group"><option value="">全部分组</option>
{{range .Groups}}<option value="{{.}}" {{if eq . $.Group}}selected{{end}}>{{.}}</option>{{end}}</select>
<button>搜索</button>
</form>
<table><tr><th>联系人</th><th>分组</th><th>备注</th><th>往来</th><th>来源</th><th></th></tr>
{{range .Contacts}}<tr>
<td><b>{{.Name}}</b><div class="muted">{{.Email}}</div></td>
<td>{{if .Group}}<span class="badge">{{.Group}}</span>{{end}}</td>
<td class="muted">{{.Note}}</td>
<td class="muted">{{if .Frequency}}{{.Frequency}} 次{{if .LastContactAt}}<div>最近 {{date .LastContactAt}}</div>{{end}}{{else}}—{{end}}</td>
<td class="muted">{{if eq .Source "extracted"}}历史提取{{else if eq .Source "imported"}}CSV 导入{{else}}手动{{end}}</td>
<td style="white-space:nowrap">
<a href="/settings/contacts?edit={{.ID}}"><button type="button" class="plain">编辑</button></a>
<form class="inline" method="post" action="/settings/contacts/delete"
 onsubmit="return confirm('删除联系人 {{.Name}} <{{.Email}}>？')">
<input type="hidden" name="id" value="{{.ID}}"><button class="danger">删除</button></form>
</td></tr>
{{else}}<tr><td colspan="6" class="muted">暂无联系人。可以手动添加，或从历史邮件一键提取。</td></tr>{{end}}
</table>
</div>
</div></main></div>{{template "foot"}}{{end}}

{{define "compose"}}{{template "head" .}}
<div class="shell two">
{{template "nav" .}}
<main class="content"><div class="inner">
<h2>{{if .Form.DraftID}}编辑草稿{{else}}写信{{end}}
{{if eq .Form.Source "ai"}}<span class="aibadge">AI 草稿 · 待你审批</span>{{end}}</h2>
{{if eq .Form.Source "ai"}}<p class="hint">这是 AI 通过 MCP 创建的草稿。检查收件人、主题与正文无误后点「发送」即完成审批；也可以先修改再发。</p>{{end}}
{{template "flash" .}}
<div class="card">
<form class="composeform" method="post" enctype="multipart/form-data" id="composeform">
<input type="hidden" name="draft_id" id="f-draft-id" value="{{.Form.DraftID}}">
<input type="hidden" name="in_reply_to" value="{{.Form.InReplyTo}}">
<input type="hidden" name="references" value="{{.Form.References}}">
<label class="f">发件账号</label>
<select name="account_id" id="f-account" style="width:100%">
{{range .Accounts}}<option value="{{.ID}}" {{if eq .ID $.Form.AccountID}}selected{{end}}>{{.Email}}{{if .DisplayName}}（{{.DisplayName}}）{{end}}</option>{{end}}
</select>
<label class="f">收件人</label>
<div class="addrwrap"><input type="text" name="to" class="addrinput" value="{{.Form.To}}" placeholder="多个地址用逗号分隔，输入姓名/邮箱从通讯录补全" autocomplete="off"><div class="addrsuggest"></div></div>
<div class="grid2">
<div><label class="f">抄送</label>
<div class="addrwrap"><input type="text" name="cc" class="addrinput" value="{{.Form.Cc}}" placeholder="可选" autocomplete="off"><div class="addrsuggest"></div></div></div>
<div><label class="f">密送</label>
<div class="addrwrap"><input type="text" name="bcc" class="addrinput" value="{{.Form.Bcc}}" placeholder="可选（已带账号默认密送）" autocomplete="off"><div class="addrsuggest"></div></div></div>
</div>
<label class="f">主题</label>
<input type="text" name="subject" value="{{.Form.Subject}}" placeholder="主题">
<label class="f">正文</label>
<textarea name="body" rows="16">{{.Form.Body}}</textarea>
<label class="f">附件 <span class="muted">（单文件 ≤ {{.MaxAttachMB}}MB，总计 ≤ {{.MaxTotalMB}}MB）</span></label>
{{if .Form.Attachments}}<p class="muted">草稿已有附件：{{range .Form.Attachments}}📎 {{.Filename}} {{end}}<br>重新选择文件将替换已有附件；不选则保留。</p>{{end}}
<input type="file" name="attachments" multiple>
<p style="display:flex;gap:10px;margin-top:20px;flex-wrap:wrap;align-items:center">
<button formaction="/compose/send" onclick="return confirm('确认发送这封邮件？')">发送</button>
<button class="plain" formaction="/compose/save">存草稿</button>
<a href="/drafts"><button type="button" class="plain">草稿箱</button></a>
<span class="muted" id="autosave-state"></span>
</p>
</form>
</div>
</div></main></div>
<script>
(function(){
var form=document.getElementById('composeform'),state=document.getElementById('autosave-state'),dirty=false;
form.addEventListener('input',function(){dirty=true});
setInterval(function(){
  if(!dirty)return;
  var fd=new FormData(form);
  fd.delete('attachments');
  fd.set('autosave','1');
  fetch('/compose/save',{method:'POST',body:fd}).then(function(r){return r.json()})
  .then(function(d){
    if(d.ok){document.getElementById('f-draft-id').value=d.draft_id;dirty=false;
      state.textContent='已自动保存草稿 '+new Date().toLocaleTimeString();}
    else{state.textContent='自动保存失败：'+d.error;}
  }).catch(function(){state.textContent='自动保存失败（网络）';});
},15000);
// 通讯录补全：对逗号分隔的最后一段做建议，点击替换该段。
document.querySelectorAll('.addrinput').forEach(function(input){
  var box=input.parentElement.querySelector('.addrsuggest'),timer=null;
  function hide(){box.style.display='none';box.innerHTML=''}
  input.addEventListener('input',function(){
    clearTimeout(timer);
    var seg=input.value.split(/[,;，；]/).pop().trim();
    if(seg.length<1){hide();return}
    timer=setTimeout(function(){
      fetch('/contacts/suggest?q='+encodeURIComponent(seg)).then(function(r){return r.json()})
      .then(function(d){
        if(!d.contacts||!d.contacts.length){hide();return}
        box.innerHTML='';
        d.contacts.forEach(function(c){
          var item=document.createElement('div');
          item.textContent=(c.name&&c.name!==c.email?c.name+' <'+c.email+'>':c.email);
          item.addEventListener('mousedown',function(ev){
            ev.preventDefault();
            var parts=input.value.split(/[,;，；]/);
            parts[parts.length-1]=' '+(c.name&&c.name!==c.email?c.name+' <'+c.email+'>':c.email);
            input.value=parts.join(',').replace(/^\s+/,'')+', ';
            hide();input.focus();
            form.dispatchEvent(new Event('input'));
          });
          box.appendChild(item);
        });
        box.style.display='block';
      }).catch(hide);
    },180);
  });
  input.addEventListener('blur',function(){setTimeout(hide,150)});
});
})();
</script>
{{template "foot"}}{{end}}

{{define "drafts"}}{{template "head" .}}
<div class="shell two">
{{template "nav" .}}
<main class="content"><div class="inner">
<h2>草稿箱</h2>
{{template "flash" .}}
{{range .Drafts}}
<div class="card acctcard">
<div class="head">
<b>{{if .Subject}}{{.Subject}}{{else}}(无主题){{end}}</b>
{{if eq .Source "ai"}}<span class="aibadge">AI 草稿</span>{{else}}<span class="srcbadge">我的草稿</span>{{end}}
<span class="actions">
<a href="/compose?draft={{.ID}}"><button class="plain" type="button">{{if eq .Source "ai"}}查看 / 审批{{else}}继续编辑{{end}}</button></a>
<form class="inline" method="post" action="/drafts/delete"
 onsubmit="return confirm('删除这封草稿？')">
<input type="hidden" name="id" value="{{.ID}}"><button class="danger">删除</button></form>
</span></div>
<p class="muted" style="margin:8px 0 0">收件人：{{if .To}}{{joinAddrs .To}}{{else}}(未填){{end}}
· 发件账号 {{.AccountMail}} · 更新 {{date .UpdatedAt}}
{{range .Attachments}}· 📎 {{.Filename}}{{end}}</p>
{{if .Body}}<p class="muted" style="margin:6px 0 0">{{.Body}}</p>{{end}}
</div>
{{else}}<div class="card"><p class="muted">暂无草稿。点左上角「写信」开始，或让 AI 通过 MCP 建草稿给你审批。</p></div>{{end}}
</div></main></div>{{template "foot"}}{{end}}

{{define "sent"}}{{template "head" .}}
<div class="shell{{if .M}} reading{{end}}">
{{template "nav" .}}
<section class="listpane">
<div class="listhead"><h2>已发送</h2>
<p class="muted" style="margin:0">发信留痕：来源、时间、收件人与服务器 Sent 同步状态。</p></div>
<div class="msglist">
{{range .Sent}}
<a class="msg{{if and $.M (eq .ID $.M.ID)}} sel{{end}}" href="/sent?id={{.ID}}">
<span class="avatar" style="background:{{avatar .AccountMail}}">{{initial .AccountMail}}</span>
<span class="main">
<span class="row1"><span class="from">{{joinAddrs .To}}</span>
<span class="time">{{reltime .SentAt}}</span></span>
<span class="subj">{{if .Subject}}{{.Subject}}{{else}}(无主题){{end}}</span>
<span class="snip"><span class="srcbadge">{{sourceLabel .Source}}</span>
{{range .Attachments}} 📎 {{.Filename}}{{end}}</span>
</span></a>
{{else}}<div class="empty">还没有发送记录。</div>{{end}}
</div>
</section>
<section class="readpane">
{{if .M}}
<div class="readcard">
<div class="toolbar"><a href="/sent"><button class="plain" type="button">← 返回列表</button></a></div>
<h2>{{if .M.Subject}}{{.M.Subject}}{{else}}(无主题){{end}}</h2>
<div class="sendercard">
<span class="avatar" style="background:{{avatar .M.AccountMail}}">{{initial .M.AccountMail}}</span>
<div><div><b>{{.M.AccountMail}}</b> <span class="srcbadge">{{sourceLabel .M.Source}}</span></div>
<div class="muted">收件人 {{joinAddrs .M.To}}{{if .M.Cc}} · 抄送 {{joinAddrs .M.Cc}}{{end}}{{if .M.Bcc}} · 密送 {{joinAddrs .M.Bcc}}{{end}}</div>
<div class="muted">{{fulldate .M.SentAt}} · 服务器 Sent 同步：{{.M.AppendStatus}}
{{range .M.Attachments}}· 📎 {{.Filename}}{{end}}</div></div>
</div>
<div class="bodytext">{{.M.Body}}</div>
</div>
{{else}}<div class="placeholder">← 选择一封已发送邮件查看</div>{{end}}
</section>
</div>{{template "foot"}}{{end}}

{{define "settings_backup"}}{{template "head" .}}
<div class="shell settings">
{{template "nav" .}}{{template "subnav" .}}
<main class="content"><div class="inner">
<h2>备份与恢复</h2>
{{template "flash" .}}
{{if .Pending}}<div class="card" style="border-color:var(--danger)">
<h3>⏳ 有一份恢复等待重启生效</h3>
<p>备份版本 v{{.Pending.Manifest.Version}}（schema v{{.Pending.Manifest.SchemaVersion}}），
备份时间 {{date .Pending.Manifest.CreatedAt}}，于 {{date .Pending.StagedAt}} 上传暂存。
<b>重启邮枢服务后</b>将切换到这份数据；重启前界面仍是当前数据。</p>
<form class="inline" method="post" action="/settings/backup/restore/cancel"
 onsubmit="return confirm('取消这次待恢复？当前数据保持不变。')">
<button class="danger">取消待恢复</button></form>
</div>{{end}}
<div class="card">
<h3>手动备份</h3>
<p class="muted">导出完整备份包（zip）：数据库一致性快照（账号、邮件、规则、通讯录、草稿、设置都在库中）
+ manifest。备份包含全部邮件正文，请妥善保管；邮箱授权码在库中为加密形态，
<b>master.key / 主密码不在备份内</b>——恢复到新的数据目录时需保留原 master.key
（或相同的 YOUSHU_MASTER_PASSWORD），否则授权码无法解密、需重新填写。</p>
<form method="post" action="/settings/backup/create" style="display:flex;gap:14px;align-items:center;flex-wrap:wrap">
<label style="display:flex;gap:6px;align-items:center">
<input type="checkbox" name="include_attachments" value="1"> 包含附件缓存</label>
<button>立即备份并下载</button>
<button class="plain" name="store_only" value="1">仅存到服务器</button>
</form>
</div>
<div class="card">
<h3>定时自动备份</h3>
<form method="post" action="/settings/backup/schedule">
<label style="display:flex;gap:8px;align-items:center;margin:8px 0">
<input type="checkbox" name="enabled" value="1"{{if .Schedule.Enabled}} checked{{end}}> 启用自动备份</label>
<div class="grid2">
<div><label class="f">频率</label>
<select name="interval">
<option value="daily"{{if eq .Schedule.Interval "daily"}} selected{{end}}>每日</option>
<option value="weekly"{{if eq .Schedule.Interval "weekly"}} selected{{end}}>每周</option>
</select></div>
<div><label class="f">保留最近几份（仅自动备份，手动/恢复前备份不清理）</label>
<input type="number" name="keep" min="1" max="365" value="{{.Schedule.Keep}}"></div>
</div>
<label style="display:flex;gap:8px;align-items:center;margin:12px 0">
<input type="checkbox" name="include_attachments" value="1"{{if .Schedule.IncludeAttachments}} checked{{end}}>
自动备份包含附件缓存</label>
<p class="muted">存放在数据目录 <code>backups/</code>。
{{if .Schedule.LastAt}}上次自动备份：{{date .Schedule.LastAt}}。{{else}}尚未执行过自动备份。{{end}}
{{if .Schedule.LastError}}<span class="err">上次失败：{{.Schedule.LastError}}</span>{{end}}</p>
<button>保存定时设置</button>
</form>
</div>
<div class="card">
<h3>服务器上的备份</h3>
<table><tr><th>文件</th><th>大小</th><th>时间</th><th></th></tr>
{{range .BackupRows}}<tr>
<td><code>{{.Name}}</code></td><td class="muted">{{.SizeLabel}}</td><td class="muted">{{date .ModTime}}</td>
<td style="white-space:nowrap"><a href="/settings/backup/download?name={{.Name | urlquery}}"><button type="button" class="plain">下载</button></a>
<form class="inline" method="post" action="/settings/backup/delete"
 onsubmit="return confirm('删除备份 {{.Name}}？')">
<input type="hidden" name="name" value="{{.Name}}"><button class="danger">删除</button></form></td></tr>
{{else}}<tr><td colspan="4" class="muted">还没有备份。点上方「立即备份」或启用定时备份。</td></tr>{{end}}
</table>
</div>
<div class="card">
<h3>从备份恢复</h3>
<p class="muted">上传邮枢完整备份 zip。恢复前会自动把当前数据备份为
<code>pre-restore-*.zip</code>；校验通过后暂存，<b>重启服务后生效</b>。
恢复会整体替换账号、邮件、规则、通讯录与设置，请确认备份来源可信。</p>
<form method="post" class="restorerow" action="/settings/backup/restore" enctype="multipart/form-data"
 onsubmit="return confirm('确定恢复这份备份？当前数据会先自动备份，重启服务后切换到备份数据。')">
<input type="file" name="backup" accept=".zip" required>
<button class="danger">上传并暂存恢复</button>
</form>
</div>
<div class="card" id="export">
<h3>单账号邮件导出（.eml）</h3>
<p class="muted">按文件夹导出 .eml 原文 zip，附件为服务器原件（导出时逐封拉取，邮件多时需要一段时间）。
拉取失败的邮件会用本地内容重建并列入包内 <code>_export-report.txt</code> 失败清单。</p>
<form method="post" class="exportrow" action="/settings/backup/export" style="display:flex;gap:10px;flex-wrap:wrap;align-items:center">
<select name="account_id">{{range .Accounts}}<option value="{{.ID}}">{{.Email}}</option>{{end}}</select>
<button>开始导出</button></form>
{{if .ExportJob}}<div style="margin-top:14px" id="export-status">
{{if .ExportJob.Running}}<p>⏳ 正在导出… <span id="export-progress">{{.ExportJob.Done}} / {{.ExportJob.Total}}</span> 封</p>
<script>
(function(){
var id="{{.ExportJob.ID}}";
function poll(){
  fetch('/settings/backup/export/status?id='+id).then(function(r){return r.json()}).then(function(d){
    if(d.running){
      document.getElementById('export-progress').textContent=d.done+' / '+d.total;
      setTimeout(poll,1500);
    }else{ location.href='/settings/backup?export='+id+'#export'; }
  }).catch(function(){ setTimeout(poll,3000); });
}
setTimeout(poll,1500);
})();
</script>
{{else if .ExportJob.Err}}<p class="err">导出失败：{{.ExportJob.Err}}</p>
{{else}}<p class="ok">✅ 导出完成：{{.ExportJob.Result.Account}} 共 {{.ExportJob.Result.Total}} 封，
写入 {{.ExportJob.Result.Exported}} 封{{if .ExportJob.Result.Failures}}，
失败/重建 {{len .ExportJob.Result.Failures}} 封（详见包内 _export-report.txt）{{end}}。</p>
{{range .ExportJob.Result.Failures}}<div class="muted">[{{if .Reconstructed}}已重建{{else}}失败{{end}}]
{{.Folder}} UID {{.UID}}《{{.Subject}}》：{{.Error}}</div>{{end}}
<p style="margin-top:10px"><a href="/settings/backup/export/download?id={{.ExportJob.ID}}">
<button type="button">下载导出 zip</button></a></p>{{end}}
</div>{{end}}
</div>
</div></main></div>{{template "foot"}}{{end}}
`
