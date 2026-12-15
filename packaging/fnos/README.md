# 邮枢 YouShu — 飞牛 fnOS fpk 打包

本目录是邮枢的飞牛 fnOS 应用包（`.fpk`）打包层，只负责平台打包；
核心/服务端代码在项目根目录（`../../server` 等），不在此处。

## 结构

```
packaging/fnos/
├── manifest               # 应用元数据：appname=youshu、version、display_name=邮枢、
│                          #   platform=x86、service_port=18787、checkport=true、
│                          #   desktop_uidir=ui、desktop_applaunchname=youshu.Application
├── ICON.PNG               # 64x64 应用图标
├── ICON_256.PNG           # 256x256 应用图标
├── app/                   # 安装后对应 target/（TRIM_APPDEST）
│   ├── ui/
│   │   ├── config         # 飞牛桌面入口：统一网关 /app/youshu（type=iframe，窗口内打开）
│   │   └── images/
│   │       ├── icon_64.png
│   │       └── icon_256.png
│   ├── server/
│   │   └── youshu-server  # 服务端二进制（构建时由 build.sh 放入，不入库）
│   └── www/               # 预留静态资源目录（当前界面由服务端直接提供）
├── cmd/                   # 生命周期脚本
│   ├── main               # start/stop/status（status：运行 exit 0，未运行 exit 3）
│   ├── install_init / install_callback
│   ├── uninstall_init / uninstall_callback
│   ├── upgrade_init / upgrade_callback
│   └── config_init / config_callback
├── config/
│   ├── privilege          # run-as=package，用户/组 youshu
│   └── resource           # data-share：youshu、youshu/data，rw 给 youshu
├── wizard/
│   ├── install            # 安装向导：设置界面登录口令 wizard_admin_password（必填，≥6 位）
│   └── uninstall          # 卸载向导：本地数据 keep/delete 单选
├── build.sh               # 一键构建：go build + fnpack build --nosign
└── README.md
```

## 运行约定

- 飞牛桌面入口走统一网关：`type=iframe` + `gatewayPrefix=/app/youshu` +
  `gatewaySocket=youshu.sock`，在飞牛窗口内打开，飞牛校验登录态后经
  `${TRIM_APPDEST}/youshu.sock` 转发；应用自身登录口令仍需输入。
- 同时保留直连端口 `0.0.0.0:18787`（局域网直连 + MCP 客户端，
  靠应用登录口令 / MCP Token 保护）；请勿把 18787 直接暴露到公网
  （远程访问请走 VPN/反向代理 + TLS）。
- `cmd/main` 启动 `app/server/youshu-server` 时设置环境变量：
  - `YOUSHU_DATA_DIR=${TRIM_PKGVAR}` — 本地数据目录（SQLite/索引/配置）
  - `YOUSHU_SOCKET=${TRIM_APPDEST}/youshu.sock`、`YOUSHU_GATEWAY_PREFIX=/app/youshu`
  - `YOUSHU_LISTEN=0.0.0.0:18787`
  - `YOUSHU_ADMIN_PASSWORD_FILE=${TRIM_PKGVAR}/admin_password` — 界面登录口令文件
- 日志写 `${TRIM_PKGVAR}/info.log`，pid 文件 `${TRIM_PKGVAR}/app.pid`。
- 安装向导收集的 `wizard_admin_password` 以环境变量传入 `cmd/install_callback`，
  由其写入 `${TRIM_PKGVAR}/admin_password`（权限 600），服务启动时读取。
- 卸载向导选择「删除本地数据」时，`cmd/uninstall_callback` 清空
  `${TRIM_PKGVAR}` 内容；选择「保留」则不动数据，重装后可继续使用。
  两种选择都不影响邮箱服务器上的邮件。

## 构建

前置：Go、fnpack（飞牛官方打包工具，https://developer.fnnas.com/）。

```bash
cd packaging/fnos
./build.sh              # x86 包 -> youshu.fpk
ARCH=arm ./build.sh     # arm64 包 -> youshu-arm64.fpk
ARCH=all ./build.sh     # 两个包都打
# 工具不在 PATH 时：
GO=/path/to/go FNPACK=/path/to/fnpack ./build.sh
```

`build.sh` 做两步：

1. 在项目根目录交叉编译服务端（x86 用 `GOARCH=amd64`，
   arm 用 `GOARCH=arm64`）：
   `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o packaging/fnos/app/server/youshu-server ./server`
2. 临时改写 `manifest` 的 `platform`（x86/arm）后执行
   `fnpack build --nosign`，打包后恢复 manifest 原样；
   arm 包产物重命名为 `youshu-arm64.fpk`。

`app/server/youshu-server` 与 `*.fpk` 均为构建产物，已在 `.gitignore` 中忽略。

## 安装（本地调试）

1. 构建出 `.fpk` 后，用**浏览器打开 NAS 网页端**，在飞牛 fnOS 应用中心左下角选择手动安装，上传该文件。未签名包会弹「未经验证应用」安全提示，确认来源后继续。手机 App 的手动安装可能不提供该确认流程、直接报「无法安装」，不要用手机 App 装未签名包。
2. 安装向导中设置界面登录口令（至少 6 位）。
3. 安装完成后从飞牛桌面打开「邮枢」，或浏览器访问 `http://<NAS 地址>:18787/`，
   用刚设置的口令登录，再添加邮箱账号。

## 签名与上架注意事项

- `fnpack build --nosign` 生成的是**未签名包，仅供本地调试与手动安装验证**，
  不能直接上架飞牛应用中心。
- 正式上架需在飞牛应用开放平台注册开发者账号、申请开发者证书，
  用 `fnpack cert` 导入证书后执行 `fnpack build`（或
  `fnpack build --key <developer.key> --cert <developer.crt>`）签名打包，
  再按平台流程提交审核。
- 上架前请复核：`manifest` 的 `version`/`desc`/`maintainer`、图标规范、
  `platform` 覆盖（x86/arm 双包已可构建，上架时分别提交）、
  端口占用说明与隐私说明（邮箱授权码等敏感数据仅存本地、加密存储）。
