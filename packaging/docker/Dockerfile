# 邮枢 YouShu — Docker 镜像（多阶段构建，非 root 运行）
#
# 构建（在项目根目录执行，构建上下文为项目根）：
#   docker build -f packaging/docker/Dockerfile -t youshu:0.9.0 .
# 多架构（需 buildx）：
#   docker buildx build --platform linux/amd64,linux/arm64 \
#     -f packaging/docker/Dockerfile -t youshu:0.9.0 .

# ---- 构建阶段 ----
FROM golang:1.26-alpine AS build
WORKDIR /src
# 先拷依赖清单利用层缓存
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# TARGETOS/TARGETARCH 由 buildx 注入；普通 docker build 时为空，回退宿主架构
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/youshu-server ./server

# ---- 运行阶段 ----
FROM alpine:3.21
# ca-certificates：IMAP/SMTP/Webhook 的 TLS 校验；tzdata：本地时区显示；
# wget（busybox 自带）供 HEALTHCHECK 使用
RUN apk add --no-cache ca-certificates tzdata \
 && addgroup -S -g 10001 youshu \
 && adduser -S -D -H -u 10001 -G youshu youshu \
 && mkdir -p /data && chown youshu:youshu /data

COPY --from=build /out/youshu-server /usr/local/bin/youshu-server

# 环境变量（详见 packaging/docker/README.md）：
#   YOUSHU_DATA_DIR          数据目录（默认 /data，挂卷持久化）
#   YOUSHU_LISTEN            监听地址（容器内默认 0.0.0.0:18787）
#   YOUSHU_ADMIN_PASSWORD    界面登录口令（不设则首次访问走设置页；
#                            也可用 YOUSHU_ADMIN_PASSWORD_FILE 指向 secret 文件）
#   YOUSHU_MASTER_PASSWORD   授权码加密密钥派生口令（不设则用数据目录 master.key）
#   YOUSHU_SYNC_INTERVAL_MIN 轮询同步间隔分钟（默认 5）
#   YOUSHU_MCP_TOKEN_*       预置 MCP Token（READ/ORGANIZE/SEND/PURGE，可选）
ENV YOUSHU_DATA_DIR=/data \
    YOUSHU_LISTEN=0.0.0.0:18787

VOLUME ["/data"]
EXPOSE 18787
USER youshu:youshu

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:18787/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/youshu-server"]
