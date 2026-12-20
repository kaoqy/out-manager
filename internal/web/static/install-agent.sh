#!/usr/bin/env bash
set -Eeuo pipefail

SERVER=""
TOKEN=""
MODE="${EGRESS_MODE:-transparent}"
SELECT_ID="${EGRESS_MAPPING_ID:-}"
MAPPING_HOST="${EGRESS_MAPPING_HOST:-}"
ALLOW_INSECURE=0
CONFIG_DIR="/etc/egress-agent"
CONFIG_PATH="$CONFIG_DIR/config.json"
BIN_PATH="/usr/local/lib/egress-agent/egress-agent"

die() { echo "错误：$*" >&2; exit 1; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --server) [[ $# -ge 2 ]] || die "--server 缺少参数"; SERVER="$2"; shift 2 ;;
    --token) [[ $# -ge 2 ]] || die "--token 缺少参数"; TOKEN="$2"; shift 2 ;;
    --mode) [[ $# -ge 2 ]] || die "--mode 缺少参数"; MODE="$2"; shift 2 ;;
    --select) [[ $# -ge 2 ]] || die "--select 缺少参数"; SELECT_ID="$2"; shift 2 ;;
    --mapping-host) [[ $# -ge 2 ]] || die "--mapping-host 缺少参数"; MAPPING_HOST="$2"; shift 2 ;;
    --allow-insecure) ALLOW_INSECURE=1; shift ;;
    --help|-h)
      cat <<'USAGE'
用法: install-agent.sh --server <URL> --token <TOKEN> [选项]
  --mode transparent|proxy   默认 transparent（接管本机新建 TCP 出站）；proxy 仅开本地 HTTP 代理
  --select <mapping-id>      非交互选择映射（也可用 EGRESS_MAPPING_ID）
  --mapping-host <host>      覆盖服务端返回的映射主机名
  --allow-insecure           允许通过明文 HTTP 下载（仅测试环境）
USAGE
      exit 0 ;;
    *) die "未知参数: $1" ;;
  esac
done

[[ -n "$SERVER" && -n "$TOKEN" ]] || die "需要 --server 和 --token"
[[ "$MODE" == "transparent" || "$MODE" == "proxy" ]] || die "--mode 只能是 transparent 或 proxy"
[[ "$TOKEN" =~ ^[A-Za-z0-9_-]+$ ]] || die "授权令牌格式无效"
SERVER="${SERVER%/}"
# 括号表达式里不能再转义 [ 和 ]：在 bash 5.2 上 "\[" 会被当成字面反斜杠，导致整个匹配永远失败。
# 写成 []...] 的形式，让 ] 紧跟在 [ 之后作为首个字符。
[[ "$SERVER" =~ ^https?://[][A-Za-z0-9._:-]+$ ]] || die "服务端 URL 只能包含协议、主机和可选端口（不能带路径、查询或特殊字符）"
if [[ "$SERVER" == http://* && "$ALLOW_INSECURE" != "1" ]]; then
  die "拒绝通过明文 HTTP 安装。请使用 HTTPS；仅在测试环境可显式加 --allow-insecure"
fi
[[ $EUID -eq 0 ]] || die "请使用 root / sudo 执行"
command -v systemctl >/dev/null 2>&1 || die "需要 systemd"
command -v curl >/dev/null 2>&1 || die "需要 curl"
if [[ "$MODE" == "transparent" ]]; then
  command -v nft >/dev/null 2>&1 || die "透明模式需要 nftables（nft 命令）。请安装 nftables，或以 --mode proxy 安装"
fi

ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "不支持的 CPU 架构: $ARCH" ;;
esac

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
BASE="${SERVER%/}"

echo "下载 egress-agent ($ARCH)..."
curl --fail --silent --show-error --location --proto '=https,http' \
  --header "Authorization: Bearer $TOKEN" \
  --output "$TMP/egress-agent" "$BASE/download/egress-agent-linux-$ARCH"
chmod 0755 "$TMP/egress-agent"
# Stop an existing service before replacing its executable (avoids ETXTBSY)
# and let it remove its nftables rules cleanly via ExecStopPost.
systemctl stop egress-agent.service 2>/dev/null || true
install -d -m 0750 /usr/local/lib/egress-agent "$CONFIG_DIR" /var/lib/egress-agent
install -m 0755 "$TMP/egress-agent" "$BIN_PATH"

if [[ -e "$CONFIG_PATH" && -z "$SELECT_ID" ]]; then
  echo "检测到已有客户端配置，保留现有映射（如需切换映射，请加 --select <映射ID>）。"
else
  echo "正在拉取可用映射..."
  args=(--server "$BASE" --token "$TOKEN" --config "$CONFIG_PATH" --configure-only)
  [[ -n "$SELECT_ID" ]] && args+=(--select "$SELECT_ID")
  [[ -n "$MAPPING_HOST" ]] && args+=(--mapping-host "$MAPPING_HOST")
  "$BIN_PATH" "${args[@]}"
fi

cat >/etc/systemd/system/egress-agent.service <<UNIT
[Unit]
Description=Egress Mapping Client Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=$BIN_PATH --config $CONFIG_PATH --mode $MODE
ExecStopPost=-$BIN_PATH --cleanup
Restart=on-failure
RestartSec=3s
LimitNOFILE=65536
User=root
ProtectSystem=strict
ReadWritePaths=$CONFIG_DIR /var/lib/egress-agent
ProtectHome=true
PrivateTmp=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
if ! systemctl enable --now egress-agent.service; then
  echo "客户端启动失败：" >&2
  systemctl status egress-agent.service --no-pager >&2 || true
  journalctl -u egress-agent.service -n 30 --no-pager >&2 || true
  exit 1
fi

cat >/usr/local/bin/ck <<'CK'
#!/usr/bin/env bash
set -euo pipefail
BIN=/usr/local/lib/egress-agent/egress-agent
CFG=/etc/egress-agent/config.json
cmd="${1:-menu}"
case "$cmd" in
  menu) exec "$BIN" --config "$CFG" --menu ;;
  list|ls) shift; exec "$BIN" --config "$CFG" --list "$@" ;;
  use|switch) shift; [[ $# -ge 1 ]] || { echo "用法: ck use <出口ID|名称|default>"; exit 1; }; exec "$BIN" --config "$CFG" --use "$1" ;;
  rollback|reset) exec "$BIN" --config "$CFG" --rollback ;;
  status|st) exec "$BIN" --config "$CFG" --status ;;
  *) echo "用法: ck（交互菜单）| ck list | ck use <出口ID|名称|default> | ck rollback | ck status"; exit 1 ;;
esac
CK
chmod 0755 /usr/local/bin/ck

cat <<'DONE'
客户端已安装并启动。
查看状态：ck status
切换出口：ck（交互菜单，输入数字选择；0 为回滚直连）
快捷命令：ck list | ck use <出口ID|名称|default> | ck rollback
查看日志：journalctl -u egress-agent -f
DONE
if [[ "$MODE" == "transparent" ]]; then
  cat <<'DONE'
当前模式：transparent（仅 Linux TCP 新建出站连接）。UDP / QUIC / ICMP 不由本代理转发；
SSH(22)、私有/保留地址、映射服务端和本机回环已豁免。若连接异常，可先用本机控制台执行
`/usr/local/lib/egress-agent/egress-agent --cleanup` 清理本项目专属 nftables 表。
DONE
else
  cat <<'DONE'
当前模式：proxy。仅当应用显式配置 HTTP 代理 http://127.0.0.1:18080 时才会经映射出站；
不修改路由或防火墙，不影响 SSH 和其它入站服务。
DONE
fi
