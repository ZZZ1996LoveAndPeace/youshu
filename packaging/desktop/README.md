# 邮枢 YouShu — 桌面形态（最小壳）

桌面形态不引入 Electron：单二进制 `youshu-server` 在本机运行，
界面用系统浏览器打开。关掉终端/窗口即停止服务。

## 获取二进制

- 发布页下载对应平台：`youshu-server-darwin-arm64`（Apple 芯片）、
  `youshu-server-darwin-amd64`（Intel Mac）、
  `youshu-server-windows-amd64.exe`、`youshu-server-linux-amd64/arm64`；
- 或自行构建：项目根目录执行 `./packaging/build-all.sh`，产物在 `dist/`。

把二进制与启动脚本放在同一目录（macOS/Linux 二进制改名为
`youshu-server` 并 `chmod +x`；Windows 保持
`youshu-server-windows-amd64.exe` 即可）。

## 启动

- macOS / Linux：`./youshu-desktop.sh`，自动打开浏览器到
  `http://127.0.0.1:18787/`，Ctrl+C 停止。
- Windows：双击 `youshu-desktop.bat`，自动打开浏览器，
  关闭窗口停止。

首次访问设置界面登录口令，再添加邮箱账号。

## 数据目录

| 平台 | 默认数据目录 |
|---|---|
| macOS | `~/Library/Application Support/YouShu` |
| Linux | `~/.local/share/youshu`（尊重 `XDG_DATA_HOME`） |
| Windows | `%APPDATA%\YouShu` |

可用 `YOUSHU_DATA_DIR` 覆盖（例如放同步盘外的位置；
注意 SQLite 不适合放网盘同步目录）。端口可用 `YOUSHU_PORT` 改。

## 说明与限制

- 仅绑 `127.0.0.1`，不对局域网开放；要多设备访问请用
  NAS/Docker 形态或自行反代并加 HTTPS。
- 无托盘图标、无开机自启、无系统通知（新邮件提醒走 Webhook）；
  需要常驻请用 NAS/Docker 形态，或用系统自带机制
  （macOS launchd、Linux systemd user、Windows 任务计划）托管二进制。
- macOS 首次运行未签名二进制可能被 Gatekeeper 拦截：
  右键 → 打开，或在「系统设置 → 隐私与安全性」中允许。
- 数据与 NAS/Docker 形态同构：停服后拷走数据目录即可迁移
  （含 `master.key` 时按敏感数据保管；设了主密码需带同一口令）。
