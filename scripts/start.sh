#!/usr/bin/env bash
set -euo pipefail

# KUBEPILOT_ROOT 指向 KubePilot 解压目录，KUBEPILOT_ADDR 控制 Web 监听地址。
# 如果控制台和 Kubernetes 节点部署在同一台 Linux 服务器上，默认绑定节点 IP，
# 避免部署 NodeLocalDNS 后与 169.254.20.10:8080 健康检查端口冲突。
ROOT="${KUBEPILOT_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"

detect_default_addr() {
  if command -v ip >/dev/null 2>&1; then
    local node_ip
    node_ip="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i=1; i<=NF; i++) if ($i=="src") {print $(i+1); exit}}')"
    if [[ -n "$node_ip" ]]; then
      printf '%s:8080' "$node_ip"
      return
    fi
  fi
  printf ':8080'
}

ADDR="${KUBEPILOT_ADDR:-$(detect_default_addr)}"
export KUBEPILOT_ROOT="$ROOT"

# 优先使用已编译的可执行文件。部分离线搬运方式会丢失可执行权限，
# 因此这里先尝试补 chmod，再回退到 go run，方便开发调试。
if [[ -f "$ROOT/kubepilot-server" ]]; then
  chmod +x "$ROOT/kubepilot-server" 2>/dev/null || true
  exec "$ROOT/kubepilot-server" -addr "$ADDR" -root "$ROOT"
fi

cd "$ROOT/server"
exec go run . -addr "$ADDR" -root "$ROOT"
