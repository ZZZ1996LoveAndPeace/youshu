#!/bin/bash
# 邮枢 YouShu 桌面最小壳（macOS / Linux）：本地运行 server 并打开浏览器。
# 不引入 Electron；界面就是本机浏览器里的 Web UI。
#
# 用法：把本脚本与对应平台的 youshu-server 二进制放在同一目录，运行：
#   ./youshu-desktop.sh
# 可选环境变量：
#   YOUSHU_DATA_DIR  数据目录（默认 ~/Library/Application Support/YouShu（macOS）
#                    或 ~/.local/share/youshu（Linux））
#   YOUSHU_PORT      监听端口（默认 18787，仅绑 127.0.0.1）
#   YOUSHU_BIN       youshu-server 路径（默认同目录下）
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="${YOUSHU_BIN:-${SCRIPT_DIR}/youshu-server}"
PORT="${YOUSHU_PORT:-18787}"

if [ ! -x "${BIN}" ]; then
    echo "error: 未找到可执行文件 ${BIN}" >&2
    echo "请先用 packaging/build-all.sh 构建，或从发布页下载对应平台二进制放到本脚本同目录。" >&2
    exit 1
fi

if [ -z "${YOUSHU_DATA_DIR:-}" ]; then
    if [ "$(uname -s)" = "Darwin" ]; then
        YOUSHU_DATA_DIR="${HOME}/Library/Application Support/YouShu"
    else
        YOUSHU_DATA_DIR="${XDG_DATA_HOME:-${HOME}/.local/share}/youshu"
    fi
fi
mkdir -p "${YOUSHU_DATA_DIR}"

URL="http://127.0.0.1:${PORT}/"
echo "邮枢数据目录：${YOUSHU_DATA_DIR}"
echo "界面地址：${URL}（Ctrl+C 停止）"

YOUSHU_DATA_DIR="${YOUSHU_DATA_DIR}" YOUSHU_LISTEN="127.0.0.1:${PORT}" \
    "${BIN}" &
SERVER_PID=$!
trap 'kill "${SERVER_PID}" 2>/dev/null || true' INT TERM EXIT

# 等服务起来再开浏览器（最多约 5 秒）
for _ in $(seq 1 25); do
    if curl -fsS -o /dev/null "http://127.0.0.1:${PORT}/healthz" 2>/dev/null; then
        break
    fi
    sleep 0.2
done

if [ "$(uname -s)" = "Darwin" ]; then
    open "${URL}" || true
elif command -v xdg-open >/dev/null 2>&1; then
    xdg-open "${URL}" || true
fi

wait "${SERVER_PID}"
