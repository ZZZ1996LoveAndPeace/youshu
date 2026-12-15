package web

import (
	"html/template"
	"net/http"
	"time"
)

var tmpl = template.Must(template.New("youshu").Funcs(template.FuncMap{
	"date": func(t time.Time) string { return t.Format("2006-01-02 15:04") },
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

const layout = `
{{define "head"}}<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>邮枢 YouShu</title>
<style>
:root{color-scheme:light dark;--fg:#1a1a1a;--muted:#666;--border:#ddd;--accent:#2563eb;--unread:#eff6ff}
@media(prefers-color-scheme:dark){:root{--fg:#e5e5e5;--muted:#999;--border:#333;--unread:#172554}}
body{font-family:system-ui,-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;margin:0;color:var(--fg)}
header{display:flex;gap:16px;align-items:center;padding:12px 20px;border-bottom:1px solid var(--border)}
header b{font-size:18px} header a{color:var(--fg);text-decoration:none}
main{max-width:960px;margin:0 auto;padding:16px 20px}
table{width:100%;border-collapse:collapse} td,th{padding:8px;border-bottom:1px solid var(--border);text-align:left;vertical-align:top}
tr.unseen{background:var(--unread)} tr.unseen .subj{font-weight:700}
.muted{color:var(--muted);font-size:13px} .err{color:#dc2626} .ok{color:#16a34a}
input,select,button{padding:8px;font-size:15px;margin:4px 0}
button{background:var(--accent);color:#fff;border:0;border-radius:6px;cursor:pointer;padding:8px 16px}
button.plain{background:transparent;color:var(--fg);border:1px solid var(--border)}
pre{white-space:pre-wrap;word-break:break-word;line-height:1.6}
form.inline{display:inline}
</style></head><body>
<header><b>邮枢</b><a href="/">收件箱</a><a href="/accounts">账号</a><a href="/settings">设置</a><span style="flex:1"></span><a href="/logout">退出</a></header>
<main>{{end}}
{{define "foot"}}</main></body></html>{{end}}
`

const pages = `
{{define "login"}}{{template "head"}}
<h2>登录邮枢</h2>{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post"><input type="password" name="password" placeholder="界面口令" autofocus required><br>
<button>登录</button></form>{{template "foot"}}{{end}}

{{define "setup"}}{{template "head"}}
<h2>首次设置</h2><p class="muted">设置界面登录口令（至少 6 位）。</p>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post"><input type="password" name="password" placeholder="新口令" autofocus required><br>
<button>设置并进入</button></form>{{template "foot"}}{{end}}

{{define "inbox"}}{{template "head"}}
<form method="get">
<input name="q" value="{{.Query}}" placeholder="搜索主题/发件人/正文" size="32">
<select name="account"><option value="0">全部账号</option>
{{range .Accounts}}<option value="{{.ID}}" {{if eq .ID $.AccountID}}selected{{end}}>{{.Email}}</option>{{end}}</select>
<label><input type="checkbox" name="unseen" value="1" {{if .Unseen}}checked{{end}}> 只看未读</label>
<button>搜索</button> <span class="muted">未读 {{.Unread}} 封</span></form>
<table><tr><th>发件人</th><th>主题</th><th>账号</th><th>时间</th><th></th></tr>
{{range .Messages}}<tr class="{{if not .Seen}}unseen{{end}}">
<td>{{.From}}</td>
<td><a class="subj" href="/message?id={{.ID}}">{{if .Subject}}{{.Subject}}{{else}}(无主题){{end}}</a>
<div class="muted">{{.Snippet}}</div></td>
<td class="muted">{{.AccountMail}}</td><td class="muted">{{date .Date}}</td>
<td><form class="inline" method="post" action="/mark">
<input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="back" value="/">
<button class="plain" name="seen" value="{{if .Seen}}0{{else}}1{{end}}">{{if .Seen}}标未读{{else}}标已读{{end}}</button>
</form></td></tr>
{{else}}<tr><td colspan="5" class="muted">暂无邮件。先到「账号」页添加邮箱。</td></tr>{{end}}
</table>{{template "foot"}}{{end}}

{{define "message"}}{{template "head"}}
<p><a href="/">← 返回收件箱</a></p>
<h2>{{if .M.Subject}}{{.M.Subject}}{{else}}(无主题){{end}}</h2>
<p class="muted">发件人 {{.M.From}} · 收件人 {{.M.To}} · {{date .M.Date}} · 账号 {{.M.AccountMail}}{{if .M.HasAttach}} · 有附件{{end}}</p>
<form method="post" action="/mark"><input type="hidden" name="id" value="{{.M.ID}}">
<input type="hidden" name="back" value="/message?id={{.M.ID}}">
<button class="plain" name="seen" value="{{if .M.Seen}}0{{else}}1{{end}}">{{if .M.Seen}}标记未读{{else}}标记已读{{end}}</button></form>
<hr><pre>{{.M.BodyText}}</pre>{{template "foot"}}{{end}}

{{define "accounts"}}{{template "head"}}
<h2>邮箱账号</h2>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}{{if .OK}}<p class="ok">{{.OK}}</p>{{end}}
<table><tr><th>邮箱</th><th>服务器</th><th>历史范围</th><th>上次同步</th><th>状态</th><th></th></tr>
{{range .Accounts}}<tr><td>{{.Email}}</td><td class="muted">{{.IMAPHost}}:{{.IMAPPort}}</td>
<td>{{.HistoryRange}}</td><td class="muted">{{if .LastSyncAt}}{{date .LastSyncAt}}{{else}}未同步{{end}}</td>
<td class="err">{{.LastError}}</td>
<td><form class="inline" method="post" action="/accounts/sync"><input type="hidden" name="id" value="{{.ID}}"><button class="plain">同步</button></form>
<form class="inline" method="post" action="/accounts/delete" onsubmit="return confirm('删除该账号及其本地邮件？')">
<input type="hidden" name="id" value="{{.ID}}"><button class="plain">删除</button></form></td></tr>
{{else}}<tr><td colspan="6" class="muted">还没有账号。</td></tr>{{end}}</table>

<h3>添加账号</h3>
<form method="post" action="/accounts/add">
<input name="email" type="email" placeholder="邮箱地址" required size="32"><br>
<input name="auth_code" type="password" placeholder="授权码 / 应用专用密码" required size="32">
<span class="muted">QQ/163 用授权码，Gmail 用应用专用密码；加密存储，不明文落盘</span><br>
<select name="provider"><option value="">自动识别服务商</option>
<option value="qq">QQ 邮箱</option><option value="163">163 邮箱</option>
<option value="gmail">Gmail</option><option value="custom">自定义 IMAP</option></select>
<input name="imap_host" placeholder="IMAP 服务器（自定义时填）" size="24">
<input name="imap_port" placeholder="端口 993" size="8"><br>
<label>历史同步范围 <select name="history_range">
<option value="all">全部历史</option><option value="90d" selected>最近 90 天</option>
<option value="30d">最近 30 天</option><option value="new">仅新邮件</option></select></label><br>
<button>添加并同步</button></form>{{template "foot"}}{{end}}

{{define "settings"}}{{template "head"}}
<h2>MCP Token</h2>
<p class="muted">MCP 地址：<code>/mcp</code>（streamable HTTP，Bearer token）。权限分档：read 只读 / organize 可整理（标记已读等）/ send 可发信（预留）。</p>
{{if .NewToken}}<p class="ok">新 token（只显示一次，请保存）：<code>{{.NewToken}}</code></p>{{end}}
<table><tr><th>名称</th><th>权限</th><th>创建时间</th><th></th></tr>
{{range .Tokens}}<tr><td>{{.Name}}</td><td>{{.Scope}}</td><td class="muted">{{date .CreatedAt}}</td>
<td><form class="inline" method="post" action="/settings/token/delete">
<input type="hidden" name="id" value="{{.ID}}"><button class="plain">吊销</button></form></td></tr>
{{else}}<tr><td colspan="4" class="muted">暂无 token。</td></tr>{{end}}</table>
<h3>新建 token</h3>
<form method="post" action="/settings/token">
<input name="name" placeholder="名称，如 muse" required>
<select name="scope"><option value="read">read 只读</option>
<option value="organize" selected>organize 可整理</option>
<option value="send">send 可发信</option></select>
<button>生成</button></form>{{template "foot"}}{{end}}
`
