# 邮枢 YouShu — Docker 部署

Docker 形态适用于群晖、威联通、其他 NAS 与任意 Linux 服务器。
镜像为多阶段构建、非 root（uid 10001）运行，数据在 `/data` 卷，
内置 `/healthz` 健康检查。

## 快速开始（compose）

在项目根目录：

```bash
docker compose -f packaging/docker/docker-compose.yml up -d --build
```

浏览器打开 `http://<主机地址>:18787/`，首次访问设置界面登录口令，
再添加邮箱账号。升级时拉新代码后重新 `up -d --build` 即可，
数据卷保留，旧库自动迁移。

不用 compose 时：

```bash
docker build -f packaging/docker/Dockerfile -t youshu:0.9.0 .
docker run -d --name youshu --restart unless-stopped \
  -p 18787:18787 -v youshu-data:/data youshu:0.9.0
```

多架构镜像（amd64 + arm64，需 buildx）：

```bash
docker buildx build --platform linux/amd64,linux/arm64 \
  -f packaging/docker/Dockerfile -t youshu:0.9.0 .
```

## 群晖（Synology）

1. 套件中心安装 **Container Manager**。
2. 把项目目录上传到 NAS（如 `/volume1/docker/youshu-src`），
   或只用现成镜像时跳过构建相关步骤。
3. Container Manager → 项目 → 新增：路径选含
   `packaging/docker/docker-compose.yml` 的目录，
   来源选「创建 docker-compose.yml」时粘贴该文件内容，
   注意把 `build.context` 改为项目根目录的实际路径；
   也可以先在 SSH 里 `docker build` 出镜像，compose 里删掉
   `build:` 只留 `image: youshu:0.9.0`。
4. 数据卷建议绑定宿主目录便于备份：
   把 `youshu-data:/data` 换成 `/volume1/docker/youshu:/data`，
   并确保该目录对 uid 10001 可写
   （`chown -R 10001:10001 /volume1/docker/youshu`，需 SSH/root）。
5. 部署后浏览器访问 `http://<群晖地址>:18787/`。

## 威联通（QNAP）

1. App Center 安装 **Container Station**。
2. Container Station → 应用程序 → 创建：粘贴
   `docker-compose.yml` 内容（`build.context` 同上改为项目根路径，
   或预先构建镜像后只留 `image:`）。
3. 数据目录绑定到共享文件夹（如 `/share/Container/youshu:/data`），
   同样保证 uid 10001 可写。
4. 部署后访问 `http://<威联通地址>:18787/`。

## 通用 NAS / Linux 服务器

装有 Docker Engine + compose 插件即可，按「快速开始」操作。
ARM 设备（树莓派、ARM NAS）用 buildx 构建 arm64，
或在设备本机构建（Dockerfile 会按宿主架构编译）。

## 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `YOUSHU_DATA_DIR` | `/data` | 数据目录（SQLite/附件/备份/master.key） |
| `YOUSHU_LISTEN` | `0.0.0.0:18787` | 容器内监听地址 |
| `YOUSHU_ADMIN_PASSWORD` | 无 | 界面登录口令；不设走首次设置页 |
| `YOUSHU_ADMIN_PASSWORD_FILE` | 无 | 口令文件路径（适合 Docker secret） |
| `YOUSHU_MASTER_PASSWORD` | 无 | 授权码加密派生口令；不设用 `/data/master.key` |
| `YOUSHU_SYNC_INTERVAL_MIN` | `5` | 轮询同步间隔（分钟） |
| `YOUSHU_MCP_TOKEN_READ` 等 | 无 | 预置 MCP Token（READ/ORGANIZE/SEND/PURGE） |
| `TZ` | UTC | 时区，如 `Asia/Shanghai` |

## 安全提示

- **不要把 18787 直接暴露到公网。** 界面靠登录口令保护，
  MCP 靠 Bearer Token，但裸 HTTP 无加密。远程访问请走
  VPN（如 Tailscale/WireGuard）或反向代理 + HTTPS：
  Caddy/Nginx/群晖反向代理把域名指向 `127.0.0.1:18787`，
  compose 端口映射相应改为 `127.0.0.1:18787:18787`。
  MCP 地址随之变为 `https://<域名>/mcp`。
- 首次设置口令前不要让端口可被他人访问；
  或预先用 `YOUSHU_ADMIN_PASSWORD` 设好口令。
- 数据卷含加密后的邮箱授权码与 `master.key`，
  备份数据卷时按敏感数据保管；设了 `YOUSHU_MASTER_PASSWORD`
  时备份不含口令，恢复需同一口令。
- 容器非 root 运行；绑定宿主目录时注意 uid 10001 写权限，
  不要图省事把容器改回 root。
