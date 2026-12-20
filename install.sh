#!/usr/bin/env bash
# Egress Manager 一键安装脚本（使用预编译 Go 二进制，不需要安装 Go 工具链）
#
# 用法（任选其一）：
#   sudo ./install.sh
#   sudo bash <(curl -fsSL https://raw.githubusercontent.com/kaoqy/out-manager/main/install.sh)
#
# 脚本从 GitHub 仓库读取 install-server.sh 与 SHA256SUMS，
# 预编译二进制默认从 GitHub Release（v0.1.1）下载。
#
# 可选环境变量（设置了就跳过对应提问）：
#   EGRESS_PORT=8080
#   EGRESS_ADMIN_USER=admin
#   EGRESS_ADMIN_PASSWORD=至少12位
#   EGRESS_PUBLIC_URL=https://egress.example.com
#   EGRESS_REPO_RAW=https://raw.githubusercontent.com/kaoqy/out-manager/main
#   EGRESS_BIN_BASE=https://github.com/kaoqy/out-manager/releases/download/v0.1.1
set -Eeuo pipefail

REPO_RAW="${EGRESS_REPO_RAW:-https://raw.githubusercontent.com/kaoqy/out-manager/main}"
BIN_BASE="${EGRESS_BIN_BASE:-https://github.com/kaoqy/out-manager/releases/download/v0.1.1}"
die() { echo "错误：$*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "请使用 sudo 或 root 运行"
command -v curl >/dev/null 2>&1 || die "需要 curl"

SELF="${BASH_SOURCE[0]:-}"
DIR=""
if [[ -n "$SELF" && -f "$SELF" ]]; then DIR="$(cd "$(dirname "$SELF")" && pwd)"; fi

# 在仓库里运行：直接用仓库自带的 dist/ 和 scripts/install-server.sh
if [[ -n "$DIR" && -f "$DIR/scripts/install-server.sh" && -d "$DIR/dist" ]]; then
  exec bash "$DIR/scripts/install-server.sh"
fi

# 独立运行：下载安装脚本 + 预编译二进制到临时目录，校验后安装
echo "安装脚本：$REPO_RAW"
echo "预编译二进制：$BIN_BASE"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/dist"

curl -fsSL "$REPO_RAW/scripts/install-server.sh" -o "$TMP/install-server.sh" || die "下载 install-server.sh 失败"
curl -fsSL "$REPO_RAW/SHA256SUMS" -o "$TMP/SHA256SUMS" || die "下载 SHA256SUMS 失败"
for f in egress-manager egress-agent-linux-amd64 egress-agent-linux-arm64; do
  curl -fsSL "$BIN_BASE/$f" -o "$TMP/dist/$f" || die "下载 $f 失败"
done
(cd "$TMP/dist" && sha256sum -c "$TMP/SHA256SUMS") || die "二进制校验失败，已中止"
chmod +x "$TMP/dist/"*
EGRESS_DIST_DIR="$TMP/dist" bash "$TMP/install-server.sh"
