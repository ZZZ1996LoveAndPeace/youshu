package web

import (
	"fmt"
	"hash/fnv"
	"html/template"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

var tmpl = template.Must(template.New("youshu").Funcs(template.FuncMap{
	"date":     func(t time.Time) string { return t.Format("2006-01-02 15:04") },
	"fulldate": func(t time.Time) string { return t.Format("2006年1月2日 15:04") },
	"reltime":  relTime,
	"initial":  initial,
	"avatar":   avatarColor,
	"sender":   senderName,
}).Parse(layout + pages))

func render(w http.ResponseWriter, name string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if data == nil {
		data = map[string]any{}
	}
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		http.Error(w, err.Error(), 500)
	}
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

var _ = fmt.Sprintf

const layout = `
{{define "head"}}<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>邮枢 YouShu</title>
<style>
:root{color-scheme:light dark;
--bg:#f4f1ea;--panel:#fffdf8;--panel2:#faf6ee;--fg:#23201b;--muted:#8a8175;
--border:#e7dfd2;--accent:#0e7c66;--accent-fg:#fff;--hover:#f1eadd;--sel:#e3efe9;--unread-dot:#0e7c66;--badge:#0e7c66;
--chip:#efe8da;--danger:#c2410c;--shadow:0 1px 3px rgba(60,50,30,.08)}
@media(prefers-color-scheme:dark){:root{
--bg:#171512;--panel:#201d19;--panel2:#26221d;--fg:#ece5d8;--muted:#a2988a;
--border:#38322a;--accent:#2ea88c;--hover:#2c2822;--sel:#22332c;
--chip:#322c24;--shadow:none}}
*{box-sizing:border-box}
body{font-family:system-ui,-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;
margin:0;color:var(--fg);background:var(--bg);font-size:15px}
a{color:inherit;text-decoration:none}
.muted{color:var(--muted);font-size:13px}.err{color:var(--danger)}.ok{color:var(--accent)}
input,select,button{font:inherit}
button{background:var(--accent);color:var(--accent-fg);border:0;border-radius:8px;
cursor:pointer;padding:8px 16px}
button.plain{background:transparent;color:var(--fg);border:1px solid var(--border);
padding:6px 12px;border-radius:8px}
button.plain:hover{background:var(--hover)}
form.inline{display:inline}
input[type=text],input[type=email],input[type=password],input[type=search],select{
padding:8px 10px;border:1px solid var(--border);border-radius:8px;
background:var(--panel);color:var(--fg)}
/* ---- three-pane shell ---- */
.shell{display:grid;grid-template-columns:232px 380px 1fr;height:100vh;height:100dvh}
.nav{background:var(--panel2);border-right:1px solid var(--border);
padding:16px 12px;display:flex;flex-direction:column;gap:2px;overflow-y:auto}
.brand{font-size:20px;font-weight:700;padding:2px 10px 14px}
.brand small{font-size:12px;color:var(--muted);font-weight:400;margin-left:6px}
.nav a.item{display:flex;align-items:center;gap:8px;padding:8px 10px;border-radius:8px}
.nav a.item:hover{background:var(--hover)}
.nav a.item.active{background:var(--sel);font-weight:600}
.nav .count{margin-left:auto;background:var(--badge);color:#fff;font-size:12px;
border-radius:999px;padding:0 7px;line-height:18px}
.nav .count.dim{background:var(--chip);color:var(--muted)}
.nav h4{margin:16px 10px 6px;font-size:12px;color:var(--muted);font-weight:600}
.nav .acct{display:flex;align-items:center;gap:8px;padding:7px 10px;border-radius:8px;
font-size:14px;word-break:break-all}
.nav .acct:hover{background:var(--hover)}
.nav .acct.active{background:var(--sel);font-weight:600}
.nav .dot{width:8px;height:8px;border-radius:50%;flex:none}
.nav .spacer{flex:1}
/* ---- list pane ---- */
.listpane{background:var(--panel);border-right:1px solid var(--border);
display:flex;flex-direction:column;min-width:0}
.listhead{padding:14px 16px 10px;border-bottom:1px solid var(--border)}
.listhead h2{margin:0 0 10px;font-size:18px}
.searchrow{display:flex;gap:8px}.searchrow input{flex:1;min-width:0}
.filters{display:flex;gap:6px;margin-top:10px;flex-wrap:wrap}
.filters a{padding:4px 12px;border-radius:999px;background:var(--chip);font-size:13px}
.filters a.active{background:var(--accent);color:var(--accent-fg)}
.msglist{overflow-y:auto;flex:1}
.msg{display:flex;gap:10px;padding:12px 16px;border-bottom:1px solid var(--border);
position:relative}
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
.tag{display:inline-block;background:var(--chip);color:var(--muted);font-size:11px;
border-radius:4px;padding:0 5px;margin-left:4px;vertical-align:1px}
.pager{display:flex;gap:8px;align-items:center;justify-content:center;
padding:10px;border-top:1px solid var(--border);font-size:14px}
.empty{padding:40px 20px;text-align:center;color:var(--muted)}
/* ---- reading pane ---- */
.readpane{overflow-y:auto;padding:20px 28px;background:var(--bg);min-width:0}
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
/* ---- simple pages ---- */
.simple{max-width:860px;margin:0 auto;padding:24px 20px}
.card{background:var(--panel);border:1px solid var(--border);border-radius:14px;
box-shadow:var(--shadow);padding:20px 24px;margin-bottom:18px}
table{width:100%;border-collapse:collapse}
td,th{padding:9px 8px;border-bottom:1px solid var(--border);text-align:left;vertical-align:top}
.authwrap{min-height:100dvh;display:flex;align-items:center;justify-content:center;padding:20px}
.authcard{background:var(--panel);border:1px solid var(--border);border-radius:16px;
box-shadow:var(--shadow);padding:36px 40px;width:340px;max-width:100%}
.authcard h2{margin:0 0 6px}.authcard input{width:100%;margin:12px 0}
.authcard button{width:100%}
/* ---- responsive ---- */
@media(max-width:1100px){.shell{grid-template-columns:200px 320px 1fr}}
@media(max-width:820px){
.shell{grid-template-columns:1fr;height:auto}
.nav{flex-direction:row;flex-wrap:wrap;align-items:center;border-right:0;
border-bottom:1px solid var(--border);padding:10px}
.nav h4,.nav .spacer{display:none}.brand{padding:2px 8px}
.listpane{border-right:0}
.shell.reading .listpane{display:none}
.readpane{padding:14px}
}
</style></head><body>
{{end}}
{{define "nav"}}
<nav class="nav">
<div class="brand">邮枢<small>YouShu</small></div>
<a class="item {{if and (eq .View "all") (eq .AccountID 0)}}active{{end}}" href="/">📥 聚合收件箱
{{if .Counts.Unread}}<span class="count">{{.Counts.Unread}}</span>{{end}}</a>
<a class="item {{if eq .View "unseen"}}active{{end}}" href="/?view=unseen">● 未读
{{if .Counts.Unread}}<span class="count">{{.Counts.Unread}}</span>{{end}}</a>
<a class="item {{if eq .View "flagged"}}active{{end}}" href="/?view=flagged">★ 星标
{{if .Counts.Flagged}}<span class="count dim">{{.Counts.Flagged}}</span>{{end}}</a>
<a class="item {{if eq .View "attach"}}active{{end}}" href="/?view=attach">📎 有附件
{{if .Counts.Attach}}<span class="count dim">{{.Counts.Attach}}</span>{{end}}</a>
<h4>我的邮箱</h4>
{{range .Accounts}}
<a class="acct {{if eq .ID $.AccountID}}active{{end}}" href="/?account={{.ID}}">
<span class="dot" style="background:{{avatar .Email}}"></span>{{.Email}}
{{with index $.AcctUnread .ID}}{{if .}}<span class="count">{{.}}</span>{{end}}{{end}}</a>
{{else}}<div class="muted" style="padding:4px 10px">还没有账号</div>{{end}}
<div class="spacer"></div>
<a class="item {{if eq .Page "accounts"}}active{{end}}" href="/accounts">⚙ 账号管理</a>
<a class="item {{if eq .Page "settings"}}active{{end}}" href="/settings">🔑 MCP 设置</a>
<a class="item" href="/logout">退出登录</a>
</nav>
{{end}}
{{define "foot"}}</body></html>{{end}}
`

const pages = `
{{define "login"}}{{template "head"}}
<div class="authwrap"><div class="authcard">
<h2>邮枢</h2><p class="muted">人机共用的聚合邮箱</p>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post"><input type="password" name="password" placeholder="界面口令" autofocus required>
<button>登录</button></form></div></div>{{template "foot"}}{{end}}

{{define "setup"}}{{template "head"}}
<div class="authwrap"><div class="authcard">
<h2>首次设置</h2><p class="muted">设置界面登录口令（至少 6 位）。</p>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post"><input type="password" name="password" placeholder="新口令" autofocus required>
<button>设置并进入</button></form></div></div>{{template "foot"}}{{end}}

{{define "inbox"}}{{template "head"}}
<div class="shell{{if .M}} reading{{end}}">
{{template "nav" .}}
<section class="listpane">
<div class="listhead">
<h2>{{.Title}}</h2>
<form class="searchrow" method="get">
<input type="search" name="q" value="{{.Query}}" placeholder="搜索主题 / 发件人 / 正文">
{{if .AccountID}}<input type="hidden" name="account" value="{{.AccountID}}">{{end}}
{{if ne .View "all"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
<button>搜索</button></form>
<div class="filters">
<a href="{{.BaseURL}}view=all" class="{{if eq .View "all"}}active{{end}}">全部</a>
<a href="{{.BaseURL}}view=unseen" class="{{if eq .View "unseen"}}active{{end}}">未读</a>
<a href="{{.BaseURL}}view=flagged" class="{{if eq .View "flagged"}}active{{end}}">星标</a>
<a href="{{.BaseURL}}view=attach" class="{{if eq .View "attach"}}active{{end}}">有附件</a>
<span class="muted" style="align-self:center">共 {{.Counts.Total}} 封 · 未读 {{.Counts.Unread}}</span>
</div></div>
<div class="msglist">
{{range .Messages}}
<a class="msg{{if not .Seen}} unseen{{end}}{{if and $.M (eq .ID $.M.ID)}} sel{{end}}"
   href="{{$.BaseURL}}view={{$.View}}&id={{.ID}}">
<span class="avatar" style="background:{{avatar (sender .FromName .FromEmail .From)}}">{{initial (sender .FromName .FromEmail .From)}}</span>
<span class="main">
<span class="row1"><span class="from">{{sender .FromName .FromEmail .From}}</span>
{{if .Flagged}}<span title="星标">★</span>{{end}}{{if .HasAttach}}<span title="附件">📎</span>{{end}}
<span class="time">{{reltime .Date}}</span></span>
<span class="subj">{{if .Subject}}{{.Subject}}{{else}}(无主题){{end}}{{if eq $.AccountID 0}}<span class="tag">{{.AccountMail}}</span>{{end}}</span>
<span class="snip">{{.Snippet}}</span>
</span>{{if not .Seen}}<span class="udot"></span>{{end}}</a>
{{else}}<div class="empty">暂无邮件。<br>先到「账号管理」添加邮箱，或换个筛选试试。</div>{{end}}
</div>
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
</div>
<h2>{{if .M.Subject}}{{.M.Subject}}{{else}}(无主题){{end}}</h2>
<div class="sendercard">
<span class="avatar" style="background:{{avatar (sender .M.FromName .M.FromEmail .M.From)}}">{{initial (sender .M.FromName .M.FromEmail .M.From)}}</span>
<div><div><b>{{sender .M.FromName .M.FromEmail .M.From}}</b>
{{if .M.FromEmail}}<span class="muted">&lt;{{.M.FromEmail}}&gt;</span>{{end}}</div>
<div class="muted">收件人 {{.M.To}} · {{fulldate .M.Date}} · 账号 {{.M.AccountMail}}{{if .M.HasAttach}} · 📎 有附件{{end}}</div></div>
</div>
{{if .M.BodyHTML}}<iframe class="bodyhtml" sandbox="" srcdoc="{{.M.BodyHTML}}"></iframe>
{{else}}<div class="bodytext">{{.M.BodyText}}</div>{{end}}
</div>
{{else}}<div class="placeholder">← 选择一封邮件阅读</div>{{end}}
</section>
</div>{{template "foot"}}{{end}}

{{define "accounts"}}{{template "head"}}
<div class="shell" style="grid-template-columns:232px 1fr">
{{template "nav" .}}
<main class="simple" style="overflow-y:auto;width:100%">
<h2>邮箱账号</h2>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}{{if .OK}}<p class="ok">{{.OK}}</p>{{end}}
<div class="card"><table><tr><th>邮箱</th><th>服务器</th><th>历史范围</th><th>上次同步</th><th>状态</th><th></th></tr>
{{range .Accounts}}<tr><td>{{.Email}}</td><td class="muted">{{.IMAPHost}}:{{.IMAPPort}}</td>
<td>{{.HistoryRange}}</td><td class="muted">{{if .LastSyncAt}}{{date .LastSyncAt}}{{else}}未同步{{end}}</td>
<td class="err">{{.LastError}}</td>
<td><form class="inline" method="post" action="/accounts/sync"><input type="hidden" name="id" value="{{.ID}}"><button class="plain">同步</button></form>
<form class="inline" method="post" action="/accounts/delete" onsubmit="return confirm('删除该账号及其本地邮件？')">
<input type="hidden" name="id" value="{{.ID}}"><button class="plain">删除</button></form></td></tr>
{{else}}<tr><td colspan="6" class="muted">还没有账号。</td></tr>{{end}}</table></div>
<div class="card"><h3>添加账号</h3>
<form method="post" action="/accounts/add">
<input name="email" type="email" placeholder="邮箱地址" required size="32"><br><br>
<input name="auth_code" type="password" placeholder="授权码 / 应用专用密码" required size="32">
<span class="muted">QQ/163 用授权码，Gmail 用应用专用密码；加密存储，不明文落盘</span><br><br>
<select name="provider"><option value="">自动识别服务商</option>
<option value="qq">QQ 邮箱</option><option value="163">163 邮箱</option>
<option value="gmail">Gmail</option><option value="custom">自定义 IMAP</option></select>
<input name="imap_host" placeholder="IMAP 服务器（自定义时填）" size="24">
<input name="imap_port" placeholder="端口 993" size="8"><br><br>
<label>历史同步范围 <select name="history_range">
<option value="all">全部历史</option><option value="90d" selected>最近 90 天</option>
<option value="30d">最近 30 天</option><option value="new">仅新邮件</option></select></label><br><br>
<button>添加并同步</button></form></div>
</main></div>{{template "foot"}}{{end}}

{{define "settings"}}{{template "head"}}
<div class="shell" style="grid-template-columns:232px 1fr">
{{template "nav" .}}
<main class="simple" style="overflow-y:auto;width:100%">
<h2>MCP Token</h2>
<p class="muted">MCP 地址：<code>/mcp</code>（streamable HTTP，Bearer token）。权限分档：read 只读 / organize 可整理（标记已读等）/ send 可发信（预留）。</p>
{{if .NewToken}}<p class="ok">新 token（只显示一次，请保存）：<code>{{.NewToken}}</code></p>{{end}}
<div class="card"><table><tr><th>名称</th><th>权限</th><th>创建时间</th><th></th></tr>
{{range .Tokens}}<tr><td>{{.Name}}</td><td>{{.Scope}}</td><td class="muted">{{date .CreatedAt}}</td>
<td><form class="inline" method="post" action="/settings/token/delete">
<input type="hidden" name="id" value="{{.ID}}"><button class="plain">吊销</button></form></td></tr>
{{else}}<tr><td colspan="4" class="muted">暂无 token。</td></tr>{{end}}</table></div>
<div class="card"><h3>新建 token</h3>
<form method="post" action="/settings/token">
<input name="name" placeholder="名称，如 muse" required>
<select name="scope"><option value="read">read 只读</option>
<option value="organize" selected>organize 可整理</option>
<option value="send">send 可发信</option></select>
<button>生成</button></form></div>
</main></div>{{template "foot"}}{{end}}
`
