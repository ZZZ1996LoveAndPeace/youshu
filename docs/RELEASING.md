# 邮枢 YouShu 发布流程

## 版本约定

- 语义化版本 `x.y.z`；当前阶段功能版递增 minor，修复版递增 patch。
- 版本号三处同步：`core/types.go` 的 `Version`、
  `packaging/fnos/manifest` 的 `version`（含 `changelog`）、
  README 更新日志。Docker 镜像标签与 compose 示例随版本更新。
- schema 变更必须纯增量迁移，旧库升级不丢数据；
  发布说明里写明 schema 版本与迁移内容。

## 发布前检查

1. `go vet ./... && go test ./...` 全过。
2. 本地冒烟：起 server，登录、收件箱、设置页、MCP initialize 正常。
3. 升级兼容：用上一版数据目录启动新版，账号/邮件/Token 保留。
4. README 更新日志、manifest changelog 已写。

## 构建产物

```bash
# 多架构单二进制（linux amd64/arm64、windows amd64、darwin amd64/arm64）
./packaging/build-all.sh            # 产物 dist/ + SHA256SUMS

# 飞牛 fpk（x86 + arm64 双包，未签名）
ARCH=all ./packaging/fnos/build.sh  # youshu.fpk / youshu-arm64.fpk

# Docker 镜像（多架构需 buildx）
docker build -f packaging/docker/Dockerfile -t youshu:<version> .
docker buildx build --platform linux/amd64,linux/arm64 \
  -f packaging/docker/Dockerfile -t youshu:<version> .
```

CI（`.github/workflows/ci.yml`）在 push/PR 时自动跑
vet/test、多架构构建、fpk 双包、Docker 构建与冒烟，
产物作为 workflow artifacts 上传。

## 发布步骤

1. 本地 commit 版本变更，打 tag：`git tag v<version>` 并推送。
2. GitHub Release 附上：`dist/` 五个二进制 + `SHA256SUMS`、
   `youshu.fpk`、`youshu-arm64.fpk`，写明升级方式与注意事项
   （未签名 fpk 需网页端手动安装、数据保留、schema 迁移）。
3. Docker 镜像推送到选定 registry（待定）并打
   `<version>` 与 `latest` 两个标签。
4. 飞牛应用中心上架（后续）：注册开发者账号、申请证书，
   `fnpack build` 签名打包后提交审核，见
   `packaging/fnos/README.md`。

## 形态矩阵

| 形态 | 产物 | 适用 | 文档 |
|---|---|---|---|
| 飞牛 fnOS | `youshu.fpk`（x86）/ `youshu-arm64.fpk` | 飞牛 NAS | `packaging/fnos/README.md` |
| Docker | 镜像 + compose | 群晖/威联通/其他 NAS、Linux 服务器 | `packaging/docker/README.md` |
| 桌面 | 单二进制 + 启动脚本 | macOS/Windows/Linux 本机 | `packaging/desktop/README.md` |
| 裸二进制 | `dist/youshu-server-*` | 自行托管（systemd 等） | 本文 |

手机形态后续再定（本地核心或连接自家 server 的客户端）。
