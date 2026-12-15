# 邮枢 YouShu

人机共用的聚合邮箱：人日常看/回信，AI 通过 MCP 筛选、标记、代发（草稿审批）。
自托管，数据在自己手里。暂定名，上架前再定。

## 为什么做

现有 NAS 邮箱客户端的 MCP 缺标记已读，且 QQ 邮箱 IMAP 有 greeting 时序 bug
（未等服务器 greeting 就发 LOGIN，被 QQ 静默丢弃）。邮枢从第一天就把
「AI 可整理」和各家邮箱怪癖当一等公民。

## 架构（分层模块，跨形态复用）

```
core/       Go 库：账号、IMAP 同步引擎、SQLite 存储、搜索。不感知平台。
mcp/        MCP 服务层（streamable HTTP，Bearer token 权限：mail:read/organize/send/purge、contacts:read）
web/        Web 界面（服务端渲染 + 少量 JS）
server/     常驻服务入口：core+mcp+web 单二进制
packaging/  各平台打包（fnos/ 飞牛 fpk、docker/、desktop/、build-all.sh）
```

后续拆 GitHub 多仓库时，core / mcp / web / 各 packaging 可独立成仓；
当前 monorepo 单 Go module `github.com/youshu/youshu`。

## 更新日志

### 0.9.6
- 飞牛 fnOS 改为统一网关 + iframe 窗口内打开：桌面图标在飞牛窗口内
  打开邮枢（`/app/youshu`，飞牛校验登录态后经 Unix Socket 转发），
  不再跳独立页面；服务端新增 `YOUSHU_SOCKET`/`YOUSHU_GATEWAY_PREFIX`
  网关监听（与 TCP 并存），网关层剥离路径前缀并重写页面链接、
  重定向与会话 Cookie，SSE 实时刷新在网关下可用；`X-Trim-*` 身份头
  仅在 Socket 入口信任、TCP 入口剥离，应用自身登录口令不变。
  18787 直连端口保留，供局域网直连与 MCP 客户端使用

### 0.9.5
- 手机端全页面布局审计修复（约 390px 逐页核对）：规则新建/编辑的
  条件行不再挤压（字段下拉独占一行、值输入框与删除按钮下一行）；
  阅读页（收件箱/已发送）长发件邮箱、收件人列表、长主题、长附件名
  换行不溢出，工具栏「移动到」下拉限宽不被长文件夹名撑破；
  账号高级参数的端口/加密两列可收缩；通讯录 CSV 导入、备份恢复的
  文件上传行可换行，文件选择框限宽；抽屉导航长文件夹名/保存搜索名
  换行；设置内容中的长 URL/邮箱/主机名等长串文本换行（账号错误
  信息、规则摘要、草稿预览、诊断详情等）；通讯录搜索与备份导出的
  下拉与按钮同行；系统「运行信息」表就地换行不再横向滚动；
  阅读/批量工具栏按钮加大触控高度。桌面端布局不受影响

### 0.9.4
- 手机端设置中心布局修复：设置页在窄屏恢复单列（此前桌面三列
  规则未被移动端覆盖，顶栏被挤、内容截断）；顶栏一行固定，
  二级导航改顶部横向滚动标签行，内容单列全宽独立滚动，
  卡片/表单字段全宽、表格横向滚动。桌面端不受影响

### 0.9.3
- 手机端（≤820px）布局修复：顶部只留一行紧凑栏（☰ 菜单/邮枢标识/
  未读总数徽标/写信），草稿箱/已发送/聚合/未读/星标/有附件/账号
  列表/设置中心/退出收进抽屉式侧边菜单（点 ☰ 滑出、点遮罩或导航项
  关闭，抽屉内账号可折叠、列表可滚动）；邮件列表占满剩余高度独立
  滚动，搜索与筛选行紧凑化，批量操作栏未选中时收起、选中后出现；
  阅读页手机端全屏、工具栏吸顶。桌面端布局不受影响

### 0.9.2
- 左栏布局锁死：顶部（写信/草稿箱/已发送/聚合收件箱/未读/星标/
  有附件）与底部（设置中心/退出）固定不滚，中间「我的邮箱」账号
  列表单独滚动，账号再多也不会把设置中心顶走；设置中心页同样适用
- 账号文件夹可折叠/展开：点账号行箭头切换，默认只展开当前选中
  账号、其余折叠，折叠状态用 localStorage 记忆；未读徽标与同步
  状态点折叠时仍可见；窄屏保持单列横排导航

### 0.9.1
- 收信历史范围添加后可调整：编辑账号页可改全部/90 天/30 天/仅新邮件
  （范围以添加账号时间为基准，之后的新邮件始终同步）。扩大范围保存后
  下次同步补拉更早历史——IMAP 重置游标搜更宽窗口、已入库 UID 跳过
  不重复下载，POP3 忘记被范围过滤/基线的 UIDL 重新考虑，已下载的
  （含本地已删）永不重复拉取；补拉的旧邮件不触发规则与新邮件提醒。
  缩小范围不删除已同步的本地邮件，只影响今后补拉
- 升级兼容：schema v9 纯增量（history_backfill 标记、POP3 UIDL
  downloaded 区分），账号/邮件/Token 全部保留

### 0.9.0
- 跨形态打包：新增 Docker 形态（`packaging/docker/`，多阶段构建、
  非 root、`/data` 卷、健康检查、compose 示例，含群晖/威联通/
  通用 NAS 部署与反代 HTTPS 说明）；桌面最小壳
  （`packaging/desktop/`，本地运行 + 自动打开浏览器，
  macOS/Linux/Windows 启动脚本，不引入 Electron）
- 多架构：`packaging/build-all.sh` 交叉编译 linux amd64/arm64、
  windows amd64、darwin amd64/arm64 单二进制 + SHA256SUMS；
  飞牛 fpk 增加 arm64 包（`ARCH=arm|all ./packaging/fnos/build.sh`，
  产物 `youshu-arm64.fpk`，x86 包保持 `youshu.fpk`）
- 发布流程：`docs/RELEASING.md`（版本约定/产物/发布步骤/形态矩阵）、
  GitHub Actions CI（vet/test、多架构构建、fpk 双包、Docker 冒烟）
- 无功能与 schema 变更，升级数据保留

### 0.8.0
- 备份与恢复：设置中心新增「备份与恢复」页。手动导出完整备份 zip
  （VACUUM INTO 数据库一致性快照 + manifest.json，可选附件缓存；账号/
  邮件/规则/通讯录/草稿/设置随库）；定时自动备份（每日/每周，保留
  最近 N 份，存数据目录 backups/，可下载/删除）；从备份恢复（上传校验
  manifest/schema/完整性，恢复前自动备份当前数据为 pre-restore 包，
  暂存后重启服务生效，可取消待恢复）。授权码在库中为加密形态，
  master.key/主密码不在备份内，界面与 manifest 均明示需妥善保管与
  恢复到新目录时的密钥要求
- 单账号邮件导出：按文件夹导出 .eml 原文 zip（附件为服务器原件，
  导出时逐封拉取；异步任务带进度，失败清单在界面与包内
  _export-report.txt，拉取失败用本地内容重建并标注）
- 高级搜索：`from:`/`to:`/`subject:`/`has:attachment`/
  `is:unread|read|starred|unstarred`/`before:`/`after:`/`account:`/
  `folder:` 与关键词、"引号短语"组合（AND），搜索框带语法提示；
  保存的搜索（命名、左导航快捷入口、同名更新）；结果关键词高亮
  （逐段转义防 XSS）。MCP `search_messages` 支持同一语法
- 升级兼容：旧库自动迁移（schema v8 纯增量，新增 saved_searches），
  账号/邮件/Token/规则/通讯录全部保留

### 0.7.0
- 收信分类规则：设置中心新增「收信分类规则」页。条件（发件人包含/等于、
  主题包含、正文包含、收件账号、是否有附件；全部满足/任一满足），动作
  （移动到文件夹、标已读、星标、归档、删除到回收站、跳过提醒）；规则
  排序、启停、命中计数与最近命中时间、执行失败记录。仅对新到达收件箱的
  邮件自动执行（入库后、提醒前，跳过提醒可抑制 Webhook），不回溯历史；
  「对现有邮件执行」为显式手动操作并明示范围（收件箱最近 1000 封）。
  预置模板一键添加可编辑：验证码邮件、账单与发票、推广邮件
- 通讯录：联系人姓名/邮箱/备注/分组，手动增删改、搜索与分组筛选；
  从历史邮件一键提取常用联系人（按往来频次取前 100，排除自己的邮箱，
  已存在的只更新频次）；CSV 导入/导出（中英文表头均可，坏行跳过并报告）；
  写信收件人/抄送/密送输入时从通讯录自动补全
- MCP 新工具：`list_rules`/`create_rule`/`delete_rule`（mail:organize；
  delete_rule 删除的是规则定义、已分类邮件不受影响，工具说明要求先与
  用户确认）、`list_contacts`/`search_contacts`（新增独立权限
  contacts:read，旧 Token 不自动获得，设置页生成 Token 时可勾选）
- 升级兼容：旧库自动迁移（schema v7 纯增量），账号/邮件/Token/草稿/
  已发送全部保留

### 0.6.0
- IMAP IDLE 实时监听：每账号收件箱长连接（能力探测，无 IDLE 自动回退轮询），
  新邮件到达立即增量同步；断线指数退避重连，29 分钟周期重发 IDLE 防超时；
  编辑账号页可开关；与按账号轮询共存（轮询覆盖其他文件夹与状态对账，
  同步门防重复、排队触发不丢失）。QQ 等 greeting、163 ID 命令怪癖沿用
- POP3 收信：账号协议可选 POP3（QQ/163/Gmail 等 995 SSL 预设），UIDL 去重
  增量拉取（本地删除后也不重复下载），历史同步范围生效（「仅新邮件」先
  基线已有 UIDL）；默认不删服务器原件（只读安全模式），设置里可改
  「下载后删除」并明示风险。POP3 账号的已读/星标/移动/删除/归档/彻底
  删除仅本地（界面与 MCP 明示无服务器同步），附件按 UIDL 回拉，发信仍走 SMTP
- 新邮件提醒落地：core 新邮件事件 → 可配置 Webhook（URL + 自定义请求头，
  POST JSON 含账号/发件人/主题/摘要/时间，失败有限重试，设置中心新增
  「提醒」页：配置、测试按钮、关键词/发件人白名单过滤）+ 界面未读徽标
  SSE 实时刷新。首次历史导入不触发；不做手机推送、不绑个人网络拓扑
- 同步状态可见：左导航账号旁实时/轮询状态点，账号卡与系统诊断显示
  IDLE 连接状态、回退原因与最近新邮件时间；MCP list_accounts 带同步状态
- 升级兼容：旧库自动迁移（schema v6，纯增量），账号/邮件/Token/草稿/
  已发送全部保留；已有 IMAP 账号默认开启 IDLE 并回填 POP3 预设

### 0.5.0
- 邮件整理体系：星标（`STORE \Flagged` 同步回服务器，列表/阅读页可切换，
  星标筛选跨文件夹）；文件夹同步（LIST + 特殊文件夹识别
  Sent/Drafts/Trash/Junk/Archive，修改版 UTF-7 名称解码），收件箱与
  特殊文件夹每轮自动同步、用户文件夹打开时按需同步，各文件夹独立
  UID 游标与状态对账（已读/星标/删除、服务器已消失邮件本地清理）
- 移动/删除/归档：UID MOVE（无 MOVE 能力时 COPY+删除标记+expunge
  回退，COPYUID 对齐本地记录）；删除=移到回收站，无回收站的账号为
  服务器标记 `\Deleted` 并本地隐藏（界面明示）；归档=移到归档文件夹
  （缺失时尝试创建）；回收站内可彻底删除（expunge，不可恢复，二次确认）
- 附件：同步时只存元数据（文件名/大小/分段号），阅读页附件列表，
  点击下载才按需拉取（`BODY.PEEK[part]`，失败回退整封拉取）并本地缓存；
  旧邮件附件信息首次打开时自动补齐
- 批量操作：列表多选/全选本页，批量标已读/未读/星标/归档/删除/
  彻底删除（回收站内）/移动（单账号视图），反馈成功/失败数
- MCP 新工具：`list_folders`、`list_attachments`（mail:read），
  `mark_starred`/`mark_unstarred`/`move_message`/`delete_message`/
  `archive_message`（mail:organize），`purge_message`（新增独立高危
  权限 mail:purge，不被 mail:send 或旧 Token 隐含）；`list_messages`
  支持 folder/flagged_only。聚合收件箱/未读只看各账号收件箱，
  星标/有附件跨文件夹（不含回收站/垃圾邮件）
- 升级兼容：旧库自动迁移（schema v5），账号/邮件/Token 全部保留，
  收件箱游标自动播种到文件夹表

### 0.4.0
- 发信体系：SMTP 发信（465 SSL / 587 STARTTLS、AUTH LOGIN/PLAIN）、
  中文主题/正文编码、附件发送（单文件 ≤10MB、总计 ≤20MB）
- 写信界面：收件人/抄送/密送（带账号默认密送）、发件账号选择、
  自动带签名、附件上传、15 秒自动存草稿；回复/回复全部/转发
  （引用原文、Re:/Fwd:、In-Reply-To/References）
- 草稿箱：界面与 MCP 草稿同源；AI 草稿带标记，界面点发送即审批
- 已发送：本地记录 + 尽力 APPEND 到服务器 Sent 文件夹（失败不阻断），
  发信留痕（界面/AI 直接/AI 草稿审批、时间、收件人、同步状态）
- MCP 新工具：create_draft/list_drafts（mail:organize）、
  send_draft/send_mail（仅 mail:send）、list_sent（mail:read）
- 升级兼容：旧库自动迁移（schema v4），账号/邮件/Token 全部保留

### 0.3.0
- 三栏独立滚动：整页固定 100vh，左导航/邮件列表/正文各自滚动，
  长列表不再把设置入口顶到页面底部；账号/设置页同样左导航固定、
  内容区独立滚动；窄屏单列保持可用
- 设置中心：外观与阅读（主题跟随系统/浅/深、列表密度、打开自动
  标已读、每页条数）/ 邮箱与签名（账号卡片、同步错误提示、独立
  签名与默认密送）/ AI-MCP 接入 / 系统与诊断（版本、数据目录、
  数据库大小、同步状态、全部同步）。不做内置 AI
- 账号添加/编辑：服务商预设（QQ/网易/Gmail/腾讯企业/电信/阿里/
  自定义，自动填 IMAP/SMTP）、显示名称、授权码获取指引、按账号
  轮询间隔（1/5/15/30 分钟）、高级服务器参数、连接分步诊断
  （DNS → TLS 握手与 greeting → 认证）
- MCP Token 权限细化：查/读（mail:read）、整理标记
  （mail:organize）、直接发信（mail:send，高危），生成后仅显示
  一次并给出客户端 JSON 配置；记录最近使用；MCP 服务可开关；
  旧三档 Token 自动映射权限、继续可用
- 升级兼容：旧库自动迁移（schema v3），账号/邮件/Token 全部保留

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

- 多账号 IMAP / POP3 聚合（QQ / 163 / Gmail / 自定义），添加时选历史同步范围
  （全部 / 90 天 / 30 天 / 仅新邮件），添加前先验证登录
- IMAP IDLE 实时监听 + 增量同步（UID 游标 + 已读状态对账），周期轮询可配；
  POP3 UIDL 去重增量拉取，默认只读不删服务器原件，整理仅本地
- 新邮件提醒：Webhook（自定义头/过滤/重试/测试）+ 界面未读徽标 SSE 实时刷新
- 聚合收件箱、未读筛选、全文搜索（主题/发件人/正文）
- 标记已读/未读、星标、移动/删除/归档/彻底删除并同步回服务器
- 文件夹浏览与同步、附件按需下载、批量整理
- 收信分类规则（新邮件自动分类、模板、手动回溯）与通讯录
  （历史提取、CSV 导入导出、写信补全）
- MCP 工具：`list_accounts`、`list_folders`、`list_messages`、
  `search_messages`、`read_message`、`list_attachments`、`mark_read`、
  `mark_unread`、`mark_starred`、`mark_unstarred`、`move_message`、
  `delete_message`、`archive_message`、`purge_message`（mail:purge）、
  `sync_account`、草稿/发信工具、规则工具（mail:organize）、
  通讯录工具（contacts:read）（见更新日志）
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
| `YOUSHU_LISTEN` | TCP 监听地址（默认 `127.0.0.1:18787`，`off` 关闭） |
| `YOUSHU_SOCKET` | Unix Socket 路径，飞牛统一网关入口（可选，与 TCP 并存） |
| `YOUSHU_GATEWAY_PREFIX` | 网关路径前缀（默认 `/app/youshu`） |
| `YOUSHU_ADMIN_PASSWORD` / `YOUSHU_ADMIN_PASSWORD_FILE` | 界面口令（不设则首次访问设置） |
| `YOUSHU_MASTER_PASSWORD` | 用主密码派生授权码加密密钥（不设则用数据目录内 `master.key`） |
| `YOUSHU_MCP_TOKEN_READ/ORGANIZE/SEND/PURGE/CONTACTS` | 预置 MCP token（也可在界面「设置」生成） |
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

## 安装（形态矩阵）

| 形态 | 产物 | 适用 | 文档 |
|---|---|---|---|
| 飞牛 fnOS | `youshu.fpk`（x86）/ `youshu-arm64.fpk` | 飞牛 NAS | [packaging/fnos/README.md](packaging/fnos/README.md) |
| Docker | 镜像 + compose | 群晖/威联通/其他 NAS、Linux 服务器 | [packaging/docker/README.md](packaging/docker/README.md) |
| 桌面 | 单二进制 + 启动脚本 | macOS/Windows/Linux 本机 | [packaging/desktop/README.md](packaging/desktop/README.md) |
| 裸二进制 | `dist/youshu-server-*` | 自行托管（systemd 等） | [docs/RELEASING.md](docs/RELEASING.md) |

飞牛：`packaging/fnos/build.sh` 构建并打包 `.fpk`，应用中心手动安装。
发布流程与产物说明见 [docs/RELEASING.md](docs/RELEASING.md)。

## 路线图

- 验证码一键提取、规则条件扩展（正则/发件域名等）
- 各平台壳层接新邮件事件做原生通知（桌面/手机）
- 手机形态打包、飞牛应用中心上架签名

## 安全说明

- 服务默认只绑本机；绑局域网/公网时请置于反向代理之后并启用 HTTPS，
  界面口令与 MCP token 是唯一访问控制。
- 授权码只存加密形式；`master.key` 与数据库同目录，备份时请一并妥善保管，
  或改用 `YOUSHU_MASTER_PASSWORD`。
