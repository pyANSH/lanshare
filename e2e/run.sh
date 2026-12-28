#!/usr/bin/env bash
# Real browser (Playwright Chromium) against the product's LANShareCore + web/.
# Needs docker (swift:6.1), ffmpeg and node. Uses no fixed host ports.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d)"
NAME="lanshare-e2e-$$"
cleanup() { docker rm -f "$NAME" >/dev/null 2>&1 || true; rm -rf "$TMP"; }
trap cleanup EXIT

[[ -d "$ROOT/e2e/node_modules/playwright" ]] || (cd "$ROOT/e2e" && PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm ci --no-audit --no-fund)

# Solid colours tell the test which path painted the canvas: H.264 red, JPEG blue.
ffmpeg -loglevel error -f lavfi -i color=c=red:s=640x360:r=10 -t 3 -c:v libx264 -profile:v high -level 4.0 \
  -pix_fmt yuv420p -bf 0 -g 10 -x264-params aud=1:repeat-headers=1:scenecut=0 -f h264 "$TMP/red.h264"
ffmpeg -loglevel error -f lavfi -i color=c=blue:s=640x360 -frames:v 1 "$TMP/blue.jpg"
chmod 755 "$TMP"

docker run -d --name "$NAME" -v "$ROOT:/src:ro" -v "$TMP:/media:ro" \
  -e WEB_DIR=/src/web -e H264_FILE=/media/red.h264 -e JPEG_FILE=/media/blue.jpg swift:6.1 bash -c \
  'mkdir /tmp/b && cp /src/e2e/harness.swift /tmp/b/main.swift && swiftc /src/Sources/LANShareCore/*.swift /tmp/b/main.swift -o /tmp/b/harness && exec /tmp/b/harness' >/dev/null

IP="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$NAME")"
for _ in $(seq 1 240); do
  (exec 3<>"/dev/tcp/$IP/8081") 2>/dev/null && break
  [[ "$(docker inspect -f '{{.State.Running}}' "$NAME")" == "true" ]] || { docker logs "$NAME"; exit 1; }
  sleep 1
done

HARNESS_IP="$IP" node --test --test-concurrency=1 --test-reporter=spec "$ROOT/e2e/browser.test.js"
