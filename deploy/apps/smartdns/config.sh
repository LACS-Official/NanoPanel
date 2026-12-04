#!/usr/bin/env bash
# SmartDNS 配置脚本：环境变量 port / allow_lan / servers / cache_size / speed_check_mode
set -euo pipefail
say() { printf "[smartdns] %s\n" "$*"; }
die() { printf "[smartdns] 失败: %s\n" "$*" >&2; exit 1; }

port="${port:-6053}"
allow_lan="${allow_lan:-yes}"
servers="${servers:-223.5.5.5,119.29.29.29}"
cache_size="${cache_size:-1024}"
speed_check_mode="${speed_check_mode:-tcp:443,ping}"
[ "$allow_lan" = "yes" ] || allow_lan="no"
case "$port" in ''|*[!0-9]*) port=6053 ;; esac
case "$cache_size" in ''|*[!0-9]*) cache_size=1024 ;; esac

[ -x /opt/smartdns/smartdns ] || die "SmartDNS 尚未安装"
[ -d /etc/smartdns ] || mkdir -p /etc/smartdns

conf=/etc/smartdns/smartdns.conf
{
  echo "# SmartDNS 配置（由 NanoPanel 应用商店生成，可在面板「应用商店 → SmartDNS → 配置」修改）"
  echo "server-name smartdns"
  if [ "$allow_lan" = "yes" ]; then
    echo "bind [::]:${port}"
  else
    echo "bind 127.0.0.1:${port}"
  fi
  echo "speed-check-mode ${speed_check_mode}"
  echo "cache-size ${cache_size}"
  echo "cache-persist yes"
  echo "prefetch-domain yes"
  echo "serve-expired yes"
  IFS=','
  for srv in $servers; do
    srv="$(printf '%s' "$srv" | tr -d '[:space:]')"
    [ -n "$srv" ] || continue
    case "$srv" in
      udp://*)   echo "server ${srv#udp://}" ;;
      tcp://*)   echo "server-tcp ${srv#tcp://}" ;;
      tls://*)   echo "server-tls ${srv#tls://}" ;;
      https://*) echo "server-https ${srv}" ;;
      *)         echo "server ${srv}" ;;
    esac
  done
} > "$conf"
chmod 0644 "$conf"

if command -v systemctl >/dev/null 2>&1; then
  systemctl restart smartdns || die "服务重启失败，请到日志中心查看 smartdns 单元日志"
fi
say "配置已应用: DNS ${allow_lan} 端口 ${port}，缓存 ${cache_size} 条，测速 ${speed_check_mode}"
