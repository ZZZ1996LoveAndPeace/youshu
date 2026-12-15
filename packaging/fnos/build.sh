#!/bin/bash
# 构建邮枢飞牛 fnOS fpk 包。
#
# 用法：
#   ./build.sh                # 在 packaging/fnos/ 下或任意目录执行均可
#   GO=/path/to/go FNPACK=/path/to/fnpack ./build.sh
#
# 环境变量：
#   GO      Go 可执行文件，默认 go（需在 PATH 中，或用此变量指定）
#   FNPACK  fnpack 可执行文件，默认 fnpack（需在 PATH 中，或用此变量指定）
#
# 产物：packaging/fnos/ 下生成 *.fpk（fnpack 默认命名）。
# 注意：--nosign 仅供本地调试/手动安装验证；正式上架应用中心需开发者证书签名，
#       见 README.md。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

GO="${GO:-go}"
FNPACK="${FNPACK:-fnpack}"

if ! command -v "${GO}" >/dev/null 2>&1 && [ ! -x "${GO}" ]; then
    echo "error: Go not found (GO=${GO}). Install Go or set GO=/path/to/go" >&2
    exit 1
fi
if ! command -v "${FNPACK}" >/dev/null 2>&1 && [ ! -x "${FNPACK}" ]; then
    echo "error: fnpack not found (FNPACK=${FNPACK}). Download fnpack or set FNPACK=/path/to/fnpack" >&2
    exit 1
fi

mkdir -p "${SCRIPT_DIR}/app/server"

echo "==> Building youshu-server (linux/amd64) ..."
# 飞牛 x86 平台：交叉编译为 linux/amd64 静态二进制。
cd "${PROJECT_ROOT}"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    "${GO}" build -trimpath -ldflags="-s -w" \
    -o "${SCRIPT_DIR}/app/server/youshu-server" ./server

echo "==> Packaging fpk (fnpack build --nosign) ..."
cd "${SCRIPT_DIR}"
"${FNPACK}" build --nosign

echo "==> Done:"
ls -lh "${SCRIPT_DIR}"/*.fpk
