#!/usr/bin/env bash
set -euo pipefail

# The first argument can override the project root.
ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"

# Build web/dist; the Go backend serves it in production mode.
echo "Building KubePilot web assets..."
cd "$ROOT/web"
npm install
npm run build

# Build a single Linux backend executable for systemd or nohup.
echo "Building KubePilot Go server..."
cd "$ROOT/server"
go build -o "$ROOT/kubepilot-server" .

echo "Build complete: $ROOT/kubepilot-server"
