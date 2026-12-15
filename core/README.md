# core

平台无关核心库：账号、IMAP 同步引擎、SQLite 存储、全文搜索、授权码加密。

- `types.go` — Account / Message / 历史同步范围 / 服务商预设
- `imap.go` — 极简 IMAP4rev1 TLS 客户端（等 greeting、RFC2971 ID、UID SEARCH/FETCH/STORE）
- `parse.go` — MIME 解析（中文编码、HTML 转文本、附件标记）
- `store.go` — SQLite（modernc 纯 Go 驱动，FTS5 索引）+ MCP token 存储
- `crypto.go` — AES-256-GCM 授权码加密（主密码 PBKDF2 派生或本地密钥文件）
- `service.go` — 应用门面：添加账号（先验登录）、增量同步、标记已读回写、周期同步；
  `OnNewMail` 为新邮件提醒预留事件接口

约束：不 import 任何平台/打包相关代码；web 与 mcp 只通过 Service/Store 访问。
