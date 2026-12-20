#!/usr/bin/env bash
set -Eeuo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
if [[ $EUID -ne 0 ]]; then echo "请使用 sudo 运行此脚本" >&2; exit 1; fi
if ! command -v systemctl >/dev/null 2>&1; then echo "需要 systemd" >&2; exit 1; fi
systemctl disable --now egress-manager.service 2>/dev/null || true
rm -f /etc/systemd/system/egress-manager.service /etc/egress-manager.env
rm -rf /opt/egress-manager
systemctl daemon-reload
cat <<'DONE'
服务端程序已卸载。持久化数据库仍保留在 /var/lib/egress-manager/state.json。
如确认不需要备份，可手动删除该数据文件和目录。
DONE
