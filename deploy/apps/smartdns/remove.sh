#!/usr/bin/env bash
# SmartDNS 卸载脚本（连同配置一起删除）
set -euo pipefail
say() { printf "[smartdns] %s\n" "$*"; }

if command -v systemctl >/dev/null 2>&1; then
  systemctl disable --now smartdns >/dev/null 2>&1 || true
  rm -f /etc/systemd/system/smartdns.service
  systemctl daemon-reload >/dev/null 2>&1 || true
fi
rm -rf /opt/smartdns /etc/smartdns /var/cache/smartdns
say "SmartDNS 已卸载（含配置与缓存）"
