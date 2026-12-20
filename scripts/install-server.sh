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

PUBLIC_URL="${EGRESS_PUBLIC_URL:-}"
if [[ -z "$PUBLIC_URL" ]]; then read -r -p "客户端可访问的服务端 URL（如 https://egress.example.com）: " PUBLIC_URL; fi
PUBLIC_URL="${PUBLIC_URL%/}"
# 字符类里不能转义 [ 和 ]（bash 5.2 会把 \[ 当字面反斜杠，导致永远匹配失败）。
[[ "$PUBLIC_URL" =~ ^https?://[][A-Za-z0-9._:-]+$ ]] || die "URL 只能包含协议、主机和可选端口（例如 https://egress.example.com），不能带路径、查询或特殊字符"
if [[ "$PUBLIC_URL" == https://* ]]; then
  LISTEN_ADDR="127.0.0.1:$PORT"
  echo "HTTPS 模式：面板仅监听 127.0.0.1:$PORT；请在本机配置 HTTPS 反向代理，把 ${PUBLIC_URL} 转发到 http://127.0.0.1:${PORT}。"
else
  LISTEN_ADDR="0.0.0.0:$PORT"
  echo "警告：使用明文 HTTP 且面板监听所有网卡。仅建议测试环境使用；生产请改用 HTTPS。" >&2
fi

# Stop an existing service before replacing its executable (avoids ETXTBSY).
systemctl stop egress-manager.service 2>/dev/null || true
install -d -m 0750 /opt/egress-manager /opt/egress-manager/bin "$DATA_DIR"
install -m 0755 "$DIST/egress-manager" /opt/egress-manager/bin/egress-manager
for arch in amd64 arm64; do
  install -m 0755 "$DIST/egress-agent-linux-$arch" "/opt/egress-manager/egress-agent-linux-$arch"
done

INSECURE_ENV=""
if [[ "$PUBLIC_URL" == http://* ]]; then
  INSECURE_ENV="Environment=EGRESS_ALLOW_INSECURE=1"
fi
cat >/etc/systemd/system/egress-manager.service <<UNIT
[Unit]
Description=Egress Manager Control Plane
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
Environment=EGRESS_PORT=$PORT
Environment=EGRESS_LISTEN=$LISTEN_ADDR
Environment="EGRESS_PUBLIC_URL=$PUBLIC_URL"
${INSECURE_ENV}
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
服务端已安装并启动。
管理面板：${PUBLIC_URL}
服务状态：systemctl status egress-manager
监听地址：${LISTEN_ADDR}（HTTPS 模式默认仅回环，需本机反代终止 TLS 后访问；如反代在其它主机，请调整 unit 中的 EGRESS_LISTEN 并限制防火墙）
查看日志：journalctl -u egress-manager -f
数据文件：${STATE_PATH}（包含上游代理凭据、映射密码，请安全备份）
出口映射端口范围默认 1024-65535；映射监听所有网卡并启用认证，请用防火墙仅允许小鸡/管理网段访问映射端口。
DONE
