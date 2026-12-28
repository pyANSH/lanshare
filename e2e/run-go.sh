#!/usr/bin/env bash
# SPDX-License-Identifier: MIT
# Real browser (Playwright Chromium) against the Go server (internal/core) + web/.
# Needs go, ffmpeg and node. HARNESS_PORT / HARNESS_CONTROL_PORT: 8080 / 8081.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO="${GO:-$(command -v go || echo "$HOME/.local/go/bin/go")}"
export HARNESS_PORT="${HARNESS_PORT:-8080}" HARNESS_CONTROL_PORT="${HARNESS_CONTROL_PORT:-8081}"
TMP="$(mktemp -d)"
PID=""
cleanup() {
  if [[ -n "$PID" ]]; then kill "$PID" 2>/dev/null || true; wait "$PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT

[[ -d "$ROOT/e2e/node_modules/playwright" ]] || (cd "$ROOT/e2e" && PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm ci --no-audit --no-fund)

# Solid colours tell the test which path painted the canvas: H.264 red, JPEG blue.
ffmpeg -loglevel error -f lavfi -i color=c=red:s=640x360:r=10 -t 3 -c:v libx264 -profile:v high -level 4.0 \
  -pix_fmt yuv420p -bf 0 -g 10 -x264-params aud=1:repeat-headers=1:scenecut=0 -f h264 "$TMP/red.h264"
ffmpeg -loglevel error -f lavfi -i color=c=blue:s=640x360 -frames:v 1 "$TMP/blue.jpg"

# A non-loopback address: plain HTTP there is what another device sees.
IP="$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n1 || true)"
if [[ -z "$IP" ]]; then
  IP="$(hostname -I | tr ' ' '\n' | grep -E '^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.)' | head -n1 || true)"
fi
[[ -n "$IP" ]] || { echo "no non-loopback IPv4 address" >&2; exit 1; }

# Fail early: otherwise the test would talk to whatever already holds the port.
for port in "$HARNESS_PORT" "$HARNESS_CONTROL_PORT"; do
  if (exec 3<>"/dev/tcp/$IP/$port") 2>/dev/null; then echo "port $port is already in use" >&2; exit 1; fi
done

(cd "$ROOT" && CGO_ENABLED=0 "$GO" build -o "$TMP/harness" ./cmd/harness)
env -u LANSHARE_WEB_DIR -u WEB_DIR H264_FILE="$TMP/red.h264" JPEG_FILE="$TMP/blue.jpg" "$TMP/harness" &
PID=$!

ready=""
for _ in $(seq 1 100); do
  kill -0 "$PID" 2>/dev/null || { echo "harness exited" >&2; exit 1; }
  if (exec 3<>"/dev/tcp/$IP/$HARNESS_CONTROL_PORT") 2>/dev/null; then ready=1; break; fi
  sleep 0.1
done
[[ -n "$ready" ]] || { echo "harness did not start" >&2; exit 1; }

cd "$ROOT"
HARNESS_IP="$IP" node --test --test-concurrency=1 --test-reporter=spec e2e/browser.test.js
