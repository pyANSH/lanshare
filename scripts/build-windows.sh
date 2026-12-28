#!/usr/bin/env bash
# SPDX-License-Identifier: MIT
# Cross-compiles LANShare for Windows: build/LANShare-windows-{amd64,arm64}.zip,
# each with LANShare.exe, README.md and LICENSE. VERSION=1.2.3 sets the version.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# A version manager's shim can be on PATH without a version to run.
GO="${GO:-go}"
"$GO" version >/dev/null 2>&1 || GO="$HOME/.local/go/bin/go"
VERSION="${VERSION:-dev}"
command -v zip >/dev/null || { echo "error: zip is not installed" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$ROOT/build"
cd "$ROOT"
for arch in amd64 arm64; do
  mkdir "$TMP/$arch"
  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" "$GO" build -trimpath \
    -ldflags "-H windowsgui -s -w -X main.version=$VERSION" \
    -o "$TMP/$arch/LANShare.exe" ./cmd/lanshare
  out="build/LANShare-windows-$arch.zip"
  rm -f "$out"
  zip -q -j "$out" "$TMP/$arch/LANShare.exe" README.md LICENSE
  echo "$out ($VERSION)"
done
