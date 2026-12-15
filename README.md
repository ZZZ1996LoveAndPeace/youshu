# 邮枢 YouShu

人机共用的聚合邮箱：人日常看/回信，AI 通过 MCP 筛选、标记、（后续）代发。
自托管，数据在自己手里。暂定名，上架前再定。

## 为什么做

现有 NAS 邮箱客户端的 MCP 缺标记已读，且 QQ 邮箱 IMAP 有 greeting 时序 bug
（未等服务器 greeting 就发 LOGIN，被 QQ 静默丢弃）。邮枢从第一天就把
「AI 可整理」和各家邮箱怪癖当一等公民。

## 架构（分层模块，跨形态复用）

```
core/       Go 库：账号、IMAP 同步引擎、SQLite 存储、搜索。不感知平台。
mcp/        MCP 服务层（streamable HTTP，Bearer token 三档：read/organize/send）
web/        Web 界面（服务端渲染 + 少量 JS）
server/     常驻服务入口：core+mcp+web 单二进制
packaging/  各平台打包（fnos/ 飞牛 fpk，后续群晖/威联通/Docker/桌面/手机）
```

后续拆 GitHub 多仓库时，core / mcp / web / 各 packaging 可独立成仓；
当前 monorepo 单 Go module `github.com/youshu/youshu`。

## 更新日志

### 0.2.0
- 三栏界面：左导航（聚合/未读/星标/有附件、账号列表带未读徽标）+
  邮件列表（头像、未读圆点、相对时间、账号标签、分页）+ 正文
  （HTML 沙箱渲染、打开自动标已读并同步回服务器）；窄屏单列，深色跟随系统
- 修复：列表时间显示同步时间（改用邮件 Date 头，失败回退 IMAP
  INTERNALDATE）；摘要混入 CSS/JS；GBK 主题乱码；发件人显示引号/尖括号原文
- 升级兼容：旧库自动迁移，数据保留；首次同步自动修复已有邮件日期与摘要

### 0.1.0 / 0.1.1
- 首个 MVP 与 fpk 权限文件格式修复

## 功能

- 多账号 IMAP 聚合（QQ / 163 / Gmail / 自定义），添加时选历史同步范围
  （全部 / 90 天 / 30 天 / 仅新邮件），添加前先验证登录
- 增量同步（UID 游标 + 已读状态对账），周期同步可配
- 聚合收件箱、未读筛选、全文搜索（主题/发件人/正文）
- 标记已读/未读并同步回服务器（IMAP `STORE \Seen`）
- MCP 工具：`list_accounts`、`list_messages`、`search_messages`、
  `read_message`、`mark_read`、`mark_unread`、`sync_account`
- 授权码 AES-256-GCM 加密存储（主密码派生或本地密钥文件），不明文落盘
- 界面登录口令；监听地址可配置，默认 `127.0.0.1:18787`

邮箱怪癖处理：QQ 等 greeting 再 LOGIN；163 登录后发 RFC 2971 ID；
Gmail 用应用专用密码；中文编码（GB18030）邮件头/正文解码。

## 构建与运行

```bash
go build -o youshu-server ./server
YOUSHU_DATA_DIR=./data ./youshu-server
# 打开 http://127.0.0.1:18787 ，首次访问设置界面口令
```

环境变量：

| 变量 | 说明 |
|---|---|
| `YOUSHU_DATA_DIR` | 数据目录（默认 `./data`） |
| `YOUSHU_LISTEN` | 监听地址（默认 `127.0.0.1:18787`） |
| `YOUSHU_ADMIN_PASSWORD` / `YOUSHU_ADMIN_PASSWORD_FILE` | 界面口令（不设则首次访问设置） |
| `YOUSHU_MASTER_PASSWORD` | 用主密码派生授权码加密密钥（不设则用数据目录内 `master.key`） |
| `YOUSHU_MCP_TOKEN_READ/ORGANIZE/SEND` | 预置 MCP token（也可在界面「设置」生成） |
| `YOUSHU_SYNC_INTERVAL_MIN` | 同步间隔分钟（默认 5） |

MCP 客户端配置示例：

```json
{
  "mcpServers": {
    "youshu": {
      "url": "http://<host>:18787/mcp",
      "headers": { "Authorization": "Bearer <token>" }
    }
  }
}
```

## 飞牛 fnOS 安装

见 [packaging/fnos/README.md](packaging/fnos/README.md)：`packaging/fnos/build.sh`
构建二进制并打包 `.fpk`，在应用中心手动安装。

## 路线图

- 发信/回复/草稿 + AI 代发审批、附件下载、星标/移动/删除/归档
- IMAP IDLE 实时监听、新邮件提醒事件接口接各平台通知
- POP3、规则过滤、验证码提取
- 群晖/威联通/Docker/桌面/手机形态打包

## 安全说明

- 服务默认只绑本机；绑局域网/公网时请置于反向代理之后并启用 HTTPS，
  界面口令与 MCP token 是唯一访问控制。
- 授权码只存加密形式；`master.key` 与数据库同目录，备份时请一并妥善保管，
  或改用 `YOUSHU_MASTER_PASSWORD`。
