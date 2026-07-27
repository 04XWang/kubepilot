param(
  # Root 指向 KubePilot 解压目录，后端会从这里定位 ansible/、archives/、runtime/ 和 web/。
  [string]$Root = (Resolve-Path "$PSScriptRoot\..").Path,
  # Addr 支持 ":8080" 或 "127.0.0.1:8080" 这类写法。
  # 如果 KubePilot 运行在启用 NodeLocalDNS 的 Linux 目标节点上，建议绑定节点 IP。
  [string]$Addr = ":8080"
)

$ErrorActionPreference = "Stop"
$env:KUBEPILOT_ROOT = $Root

# 优先使用已编译的可执行文件；没有时再回退到 go run，方便开发调试。
if (Test-Path "$Root\kubepilot-server.exe") {
  & "$Root\kubepilot-server.exe" -addr $Addr -root $Root
} else {
  Push-Location "$Root\server"
  go run . -addr $Addr -root $Root
  Pop-Location
}
