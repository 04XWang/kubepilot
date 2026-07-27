#!/usr/bin/env bash
set -euo pipefail

# Install the archived Go and Node.js toolchains on a Linux control node.
# KubePilot does not need Node.js at runtime after web/dist has been built, and
# it does not need Go at runtime after kubepilot-server has been built. These
# toolchains are archived here so an offline server can rebuild the console when
# needed.

ROOT="${KUBEPILOT_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
ARCH="${1:-linux-amd64}"
DEST="${2:-/opt/kubepilot-tools}"
TOOLS_DIR="$ROOT/archives/tools/$ARCH"
GO_ARCHIVE="$TOOLS_DIR/go1.26.5.linux-amd64.tar.gz"
NODE_ARCHIVE="$TOOLS_DIR/node-v24.18.0-linux-x64.tar.xz"

if [[ ! -f "$GO_ARCHIVE" ]]; then
  echo "Go archive not found: $GO_ARCHIVE" >&2
  exit 1
fi

if [[ ! -f "$NODE_ARCHIVE" ]]; then
  echo "Node.js archive not found: $NODE_ARCHIVE" >&2
  exit 1
fi

mkdir -p "$DEST"

# Extract Go into a versioned directory first, then update a stable symlink.
# This keeps upgrades explicit and avoids mixing files from different versions.
rm -rf "$DEST/go1.26.5"
mkdir -p "$DEST/go1.26.5"
tar -xzf "$GO_ARCHIVE" -C "$DEST/go1.26.5" --strip-components=1
ln -sfn "$DEST/go1.26.5" "$DEST/go"

# Extract Node.js the same way. The upstream tarball has a top-level directory,
# so --strip-components=1 leaves bin/node and bin/npm directly under the target.
rm -rf "$DEST/node-v24.18.0"
mkdir -p "$DEST/node-v24.18.0"
tar -xJf "$NODE_ARCHIVE" -C "$DEST/node-v24.18.0" --strip-components=1
ln -sfn "$DEST/node-v24.18.0" "$DEST/node"

cat <<EOF
Offline toolchains installed under: $DEST

Use them in the current shell:
  export PATH="$DEST/go/bin:$DEST/node/bin:\$PATH"

Verify:
  go version
  node --version
  npm --version
EOF
