#!/bin/bash
# 构建邮枢飞牛 fnOS fpk 包（x86 / arm 双架构）。
#
# 用法：
#   ./build.sh                # 默认构建 x86 包 -> youshu.fpk
#   ARCH=arm ./build.sh       # 构建 arm64 包 -> youshu-arm64.fpk
#   ARCH=all ./build.sh       # 依次构建两个包
#   GO=/path/to/go FNPACK=/path/to/fnpack ./build.sh
#
# 环境变量：
#   ARCH    x86（默认）| arm | all
#   GO      Go 可执行文件，默认 go（需在 PATH 中，或用此变量指定）
#   FNPACK  fnpack 可执行文件，默认 fnpack（需在 PATH 中，或用此变量指定）
#
# 实现说明：manifest 的 platform 字段决定包架构（x86/arm），fnpack 不支持
# 一包多架构。构建时临时改写 manifest 的 platform、交叉编译对应架构二进制，
# 打包后恢复 manifest 原样（trap 保证异常时也恢复）；arm 包产物重命名为
# youshu-arm64.fpk，x86 包保持 fnpack 默认命名（youshu.fpk）。
# 注意：--nosign 仅供本地调试/手动安装验证；正式上架应用中心需开发者证书签名，
#       见 README.md。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

GO="${GO:-go}"
FNPACK="${FNPACK:-fnpack}"
ARCH="${ARCH:-x86}"

if ! command -v "${GO}" >/dev/null 2>&1 && [ ! -x "${GO}" ]; then
    echo "error: Go not found (GO=${GO}). Install Go or set GO=/path/to/go" >&2
    exit 1
fi
if ! command -v "${FNPACK}" >/dev/null 2>&1 && [ ! -x "${FNPACK}" ]; then
    echo "error: fnpack not found (FNPACK=${FNPACK}). Download fnpack or set FNPACK=/path/to/fnpack" >&2
    exit 1
fi

MANIFEST="${SCRIPT_DIR}/manifest"
MANIFEST_BAK="$(mktemp)"
cp "${MANIFEST}" "${MANIFEST_BAK}"
restore_manifest() { cp "${MANIFEST_BAK}" "${MANIFEST}"; rm -f "${MANIFEST_BAK}"; }
trap restore_manifest EXIT

mkdir -p "${SCRIPT_DIR}/app/server"

build_one() {
    local platform="$1" goarch="$2" out_name="$3"
    echo "==> Building youshu-server (linux/${goarch}) for fnOS platform=${platform} ..."
    cd "${PROJECT_ROOT}"
    CGO_ENABLED=0 GOOS=linux GOARCH="${goarch}" \
        "${GO}" build -trimpath -ldflags="-s -w" \
        -o "${SCRIPT_DIR}/app/server/youshu-server" ./server

    # 临时改写 manifest platform（保持等号对齐格式）
    cp "${MANIFEST_BAK}" "${MANIFEST}"
    sed -i.bak -E "s/^(platform[[:space:]]*=[[:space:]]*).*/\1${platform}/" "${MANIFEST}"
    rm -f "${MANIFEST}.bak"

    echo "==> Packaging fpk (fnpack build --nosign) ..."
    cd "${SCRIPT_DIR}"
    "${FNPACK}" build --nosign

    # fnpack 产物命名以 appname 为准（youshu.fpk）；arm 包改名区分
    if [ "${out_name}" != "youshu.fpk" ]; then
        mv -f "${SCRIPT_DIR}/youshu.fpk" "${SCRIPT_DIR}/${out_name}"
    fi
    ls -lh "${SCRIPT_DIR}/${out_name}"
}

case "${ARCH}" in
    x86) build_one x86 amd64 youshu.fpk ;;
    arm) build_one arm arm64 youshu-arm64.fpk ;;
    all)
        # fnpack 产物固定名为 youshu.fpk，先暂存 x86 包再打 arm 包，避免覆盖
        build_one x86 amd64 youshu.fpk
        mv -f "${SCRIPT_DIR}/youshu.fpk" "${SCRIPT_DIR}/.youshu-x86.fpk.tmp"
        build_one arm arm64 youshu-arm64.fpk
        mv -f "${SCRIPT_DIR}/.youshu-x86.fpk.tmp" "${SCRIPT_DIR}/youshu.fpk"
        ls -lh "${SCRIPT_DIR}/youshu.fpk" "${SCRIPT_DIR}/youshu-arm64.fpk"
        ;;
    *)
        echo "error: ARCH must be x86, arm or all (got: ${ARCH})" >&2
        exit 1
        ;;
esac

echo "==> Done"
