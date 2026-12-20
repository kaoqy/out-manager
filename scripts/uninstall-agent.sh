#!/usr/bin/env bash
set -Eeuo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
[[ $EUID -eq 0 ]] || { echo "请以 root 执行" >&2; exit 1; }
systemctl disable --now egress-agent.service 2>/dev/null || true
if [[ -x /usr/local/lib/egress-agent/egress-agent ]]; then
  /usr/local/lib/egress-agent/egress-agent --cleanup 2>/dev/null || true
fi
rm -f /etc/systemd/system/egress-agent.service /etc/egress-agent/config.json /usr/local/bin/ck
rm -f /usr/local/lib/egress-agent/egress-agent
rmdir /etc/egress-agent /usr/local/lib/egress-agent 2>/dev/null || true
systemctl daemon-reload
echo "客户端已卸载；已尝试清理本项目专属 nftables 表 inet egress_agent。"
echo "若仍残留规则，可在确认表属于本项目后执行：sudo nft delete table inet egress_agent"
