param(
  # Default to the project root at scripts/...
  [string]$Root = (Resolve-Path "$PSScriptRoot\..").Path
)

$ErrorActionPreference = "Stop"

# Build web/dist; the Go backend serves it in production mode.
Write-Host "Building KubePilot web assets..."
Push-Location "$Root\web"
npm install
npm run build
Pop-Location

# Build a single backend executable for copying to a server.
Write-Host "Building KubePilot Go server..."
Push-Location "$Root\server"
go build -o "$Root\kubepilot-server.exe" .
Pop-Location

Write-Host "Build complete: $Root\kubepilot-server.exe"
