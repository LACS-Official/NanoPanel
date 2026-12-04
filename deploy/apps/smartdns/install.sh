#!/usr/bin/env bash
# SmartDNS 安装脚本：下载 pymumu/smartdns 官方预编译二进制并以 systemd 托管
set -euo pipefail
say() { printf "[smartdns] %s\n" "$*"; }
die() { printf "[smartdns] 失败: %s\n" "$*" >&2; exit 1; }
warn() { printf "[smartdns] 警告: %s\n" "$*" >&2; }
have_systemd() {
  command -v systemctl >/dev/null 2>&1 && \
    [ "$(ps -p 1 -o comm= 2>/dev/null | tr -d '[:space:]')" = "systemd" ]
}
arch_map() {
  case "$(uname -m)" in
    x86_64|amd64)  echo x86_64 ;;
    aarch64|arm64) echo aarch64 ;;
    armv7l)        echo arm ;;
    *) return 1 ;;
  esac
}

GH="${GITHUB_MIRROR:-https://github.com}"
ARCH="$(arch_map)" || die "不支持的架构: $(uname -m)（SmartDNS 提供 x86_64 / aarch64 / armv7）"
command -v curl >/dev/null 2>&1 || die "缺少 curl"
command -v od >/dev/null 2>&1 || die "缺少 od"

ASSET="smartdns-${ARCH}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

say "下载 ${ASSET}…"
downloaded=""
for base in "$GH" "https://github.com" \
            "https://ghfast.top/https://github.com" \
            "https://ghproxy.net/https://github.com"; do
  if curl -fsL --connect-timeout 8 --max-time 300 -o "${TMP}/smartdns" \
       "${base}/pymumu/smartdns/releases/latest/download/${ASSET}"; then
    downloaded="$base"
    break
  fi
  say "源不可用（${base#https://}），尝试下一个…"
done
[ -n "$downloaded" ] || die "所有下载源均失败，请检查网络或稍后重试"

# 基本校验：确认拿到的是 ELF 二进制而非镜像源的错误页
[ "$(head -c 4 "${TMP}/smartdns" | od -An -tx1 | tr -d ' \n')" = "7f454c46" ] \
  || die "下载内容不是有效的可执行文件，请稍后重试"

mkdir -p /opt/smartdns /etc/smartdns
install -m 0755 "${TMP}/smartdns" /opt/smartdns/smartdns

# 写配置：优先使用面板里已保存的值（升级安装时不覆盖用户配置）
port="${port:-6053}"
allow_lan="${allow_lan:-yes}"
servers="${servers:-223.5.5.5,119.29.29.29}"
cache_size="${cache_size:-1024}"
speed_check_mode="${speed_check_mode:-tcp:443,ping}"
case "$port" in ''|*[!0-9]*) port=6053 ;; esac
case "$cache_size" in ''|*[!0-9]*) cache_size=1024 ;; esac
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

if have_systemd; then
  cat > /etc/systemd/system/smartdns.service <<'EOF'
[Unit]
Description=SmartDNS (NanoPanel)
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/opt/smartdns/smartdns -f -c /etc/smartdns/smartdns.conf
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable smartdns >/dev/null 2>&1 || true
  if ! systemctl restart smartdns || ! systemctl is-active --quiet smartdns; then
    warn "服务未能启动，常见原因是端口被占用：若把端口设为 53，需先停用 dnsmasq / systemd-resolved"
  else
    say "服务已启动: systemctl status smartdns"
  fi
else
  say "未检测到 systemd，请手动运行: /opt/smartdns/smartdns -f -c /etc/smartdns/smartdns.conf"
fi
say "SmartDNS 安装完成，DNS 地址: 127.0.0.1:${port}（允许局域网时其他设备填本机 IP）"
