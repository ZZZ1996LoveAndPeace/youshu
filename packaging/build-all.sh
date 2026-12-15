#!/bin/bash
# 邮枢 YouShu 多架构单二进制交叉编译。
#
# 用法：
#   ./packaging/build-all.sh              # 构建全部目标到 dist/
#   GO=/path/to/go ./packaging/build-all.sh
#   TARGETS="linux/amd64 darwin/arm64" ./packaging/build-all.sh
#
# 环境变量：
#   GO       Go 可执行文件，默认 go
#   OUT_DIR  产物目录，默认 <项目根>/dist
#   TARGETS  空格分隔的目标列表，默认全部五种
#
# 产物命名：youshu-server-<os>-<arch>[.exe]，并生成 SHA256SUMS。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
GO="${GO:-go}"
OUT_DIR="${OUT_DIR:-${PROJECT_ROOT}/dist}"
TARGETS="${TARGETS:-linux/amd64 linux/arm64 windows/amd64 darwin/amd64 darwin/arm64}"

if ! command -v "${GO}" >/dev/null 2>&1 && [ ! -x "${GO}" ]; then
    echo "error: Go not found (GO=${GO}). Install Go or set GO=/path/to/go" >&2
    exit 1
fi

mkdir -p "${OUT_DIR}"
cd "${PROJECT_ROOT}"

for target in ${TARGETS}; do
    os="${target%%/*}"
    arch="${target##*/}"
    out="${OUT_DIR}/youshu-server-${os}-${arch}"
    [ "${os}" = "windows" ] && out="${out}.exe"
    echo "==> Building ${target} -> ${out}"
    CGO_ENABLED=0 GOOS="${os}" GOARCH="${arch}" \
        "${GO}" build -trimpath -ldflags="-s -w" -o "${out}" ./server
done

echo "==> Checksums"
cd "${OUT_DIR}"
# 只对本次构建的二进制算校验和；sha256sum/shasum 二选一
if command -v sha256sum >/dev/null 2>&1; then
    sha256sum youshu-server-* > SHA256SUMS
elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 youshu-server-* > SHA256SUMS
fi
ls -lh "${OUT_DIR}"
