# core

平台无关核心库：账号、IMAP（轮询 + IDLE 实时）/ POP3 同步引擎、SQLite 存储、
全文搜索、授权码加密、新邮件事件与 Webhook 投递。

- `types.go` — Account / Message / 历史同步范围 / 服务商预设（IMAP/POP3/SMTP）
- `imap.go` — 极简 IMAP4rev1 TLS 客户端（等 greeting、RFC2971 ID、UID SEARCH/FETCH/STORE）
- `idle.go` — IMAP IDLE 实时监听：每账号长连接、29 分钟刷新、退避重连、
  无 IDLE 能力回退轮询、同步状态
- `pop3.go` / `pop3_sync.go` — POP3 客户端与 UIDL 去重增量同步
  （默认只读不删原件；整理仅本地）
- `notify.go` — 新邮件事件接口（订阅）+ Webhook 配置/过滤/重试投递
- `parse.go` — MIME 解析（中文编码、HTML 转文本、附件标记）
- `store.go` — SQLite（modernc 纯 Go 驱动，FTS5 索引）+ MCP token 存储，
  schema 增量迁移（当前 v6）
- `crypto.go` — AES-256-GCM 授权码加密（主密码 PBKDF2 派生或本地密钥文件）
- `service.go` — 应用门面：添加账号（先验登录）、增量同步（同步门防
  轮询/IDLE 重复）、标记已读回写、周期同步

约束：不 import 任何平台/打包相关代码；web 与 mcp 只通过 Service/Store 访问。
