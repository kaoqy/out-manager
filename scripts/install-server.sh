#!/usr/bin/env bash
set -Eeuo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]:-$0}")/.." && pwd)"
DATA_DIR="/var/lib/egress-manager"
STATE_PATH="$DATA_DIR/state.json"
ENV_FILE="/etc/egress-manager.env"
DIST="${EGRESS_DIST_DIR:-$ROOT/dist}"

die() { echo "错误：$*" >&2; exit 1; }
[[ $EUID -eq 0 ]] || die "请使用 sudo 运行此脚本"
[[ -x "$DIST/egress-manager" ]] || die "缺少预编译的 $DIST/egress-manager；请用仓库自带 dist/，或运行 scripts/build.sh 重新编译"
for arch in amd64 arm64; do
  [[ -f "$DIST/egress-agent-linux-$arch" ]] || die "缺少 $DIST/egress-agent-linux-$arch（预编译二进制）"
done

PORT="${EGRESS_PORT:-}"
if [[ -z "$PORT" ]]; then read -r -p "管理面板监听端口 [8080]: " PORT; fi
PORT="${PORT:-8080}"
[[ "$PORT" =~ ^[0-9]+$ ]] && ((PORT >= 1 && PORT <= 65535)) || die "端口无效"

ADMIN_USER="${EGRESS_ADMIN_USER:-}"
if [[ -z "$ADMIN_USER" ]]; then read -r -p "管理员账号: " ADMIN_USER; fi
[[ "$ADMIN_USER" =~ ^[A-Za-z0-9_.@-]{1,64}$ ]] || die "账号只能包含字母、数字、_ . @ -，且不超过 64 字符"

if [[ -e "$STATE_PATH" ]]; then
  echo "发现已有数据文件 $STATE_PATH；本次更新程序，不会修改现有管理员账号和密码。"
  ADMIN_PASSWORD=""
else
  if [[ -n "${EGRESS_ADMIN_PASSWORD:-}" ]]; then
    ADMIN_PASSWORD="$EGRESS_ADMIN_PASSWORD"
  else
    read -r -s -p "管理员密码（至少 12 位）: " ADMIN_PASSWORD; echo
    read -r -s -p "再次输入管理员密码: " ADMIN_PASSWORD2; echo
    [[ "$ADMIN_PASSWORD" == "$ADMIN_PASSWORD2" ]] || die "两次密码不一致"
  fi
  (( ${#ADMIN_PASSWORD} >= 12 )) || die "密码至少 12 位"
fi

# Stop an existing service before replacing its executable (avoids ETXTBSY).
systemctl stop egress-manager.service 2>/dev/null || true
install -d -m 0750 /opt/egress-manager /opt/egress-manager/bin "$DATA_DIR"
install -m 0755 "$DIST/egress-manager" /opt/egress-manager/bin/egress-manager
for arch in amd64 arm64; do
  install -m 0755 "$DIST/egress-agent-linux-$arch" "/opt/egress-manager/egress-agent-linux-$arch"
done

cat >/etc/systemd/system/egress-manager.service <<UNIT
[Unit]
Description=Egress Manager Control Plane
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
Environment=EGRESS_PORT=$PORT
Environment=EGRESS_LISTEN=0.0.0.0:$PORT
Environment=EGRESS_ALLOW_INSECURE=1
Environment=EGRESS_DATA=$STATE_PATH
Environment=EGRESS_ADMIN_USER=$ADMIN_USER
EnvironmentFile=-$ENV_FILE
Environment=EGRESS_AGENT_AMD64=/opt/egress-manager/egress-agent-linux-amd64
Environment=EGRESS_AGENT_ARM64=/opt/egress-manager/egress-agent-linux-arm64
ExecStart=/opt/egress-manager/bin/egress-manager
Restart=on-failure
RestartSec=3s
User=root
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=$DATA_DIR

[Install]
WantedBy=multi-user.target
UNIT

install -m 0600 /dev/null "$ENV_FILE"
if [[ -n "$ADMIN_PASSWORD" ]]; then
  printf 'EGRESS_ADMIN_PASSWORD_B64=%s\n' "$(printf '%s' "$ADMIN_PASSWORD" | base64 | tr -d '\n')" >"$ENV_FILE"
fi
unset ADMIN_PASSWORD ADMIN_PASSWORD2

systemctl daemon-reload
systemctl enable --now egress-manager.service
cat <<DONE
服务端已安装并启动（HTTP 模式）。
管理面板：http://<服务器IP>:${PORT}
登录后首页会直接给出内网地址的一键安装命令（内网 IP 由面板自动识别）。
服务状态：systemctl status egress-manager
查看日志：journalctl -u egress-manager -f
数据文件：${STATE_PATH}（包含上游代理凭据、映射密码，请安全备份）
映射端口只在内网地址监听，并拒绝非内网来源的连接。
DONE
