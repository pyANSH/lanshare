#!/usr/bin/env bash
# Starts build/LANShare.app's binary and checks the HTTP API from this machine.
# Needs a logged-in macOS session (GitHub's macOS runners have one).
set -euo pipefail

fail() { echo "error: $*" >&2; exit 1; }
[[ "$(uname -s)" == "Darwin" ]] || fail "smoke-test.sh runs on macOS only."

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="$ROOT/build/LANShare.app/Contents/MacOS/LANShare"
[[ -x "$BIN" ]] || fail "run scripts/build-app.sh first ($BIN missing)"

"$BIN" &
PID=$!
cleanup() { kill "$PID" 2>/dev/null || true; wait "$PID" 2>/dev/null || true; }
trap cleanup EXIT

PORT=""
for _ in $(seq 1 30); do
  for p in $(seq 8080 8090); do
    if curl -fsS "http://127.0.0.1:$p/api/status" 2>/dev/null | grep -q '"authenticated":false'; then PORT=$p; break 2; fi
  done
  sleep 1
done
[[ -n "$PORT" ]] || fail "LANShare did not answer on ports 8080-8090"
BASE="http://127.0.0.1:$PORT"
echo "LANShare answers on $BASE"

code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }

[[ "$(code "$BASE/")" == "200" ]] || fail "GET / should be 200"
[[ "$(code "$BASE/lib.js")" == "200" ]] || fail "GET /lib.js should be 200"
[[ "$(code "$BASE/../Info.plist" --path-as-is)" == "404" ]] || fail "path traversal must be 404"
[[ "$(code -X POST -H 'Content-Type: application/json' -d '{"password":"wrong-guess-22"}' "$BASE/api/login")" == "401" ]] || fail "wrong password should be 401"
[[ "$(code -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' "$BASE/ws")" == "401" ]] || fail "/ws without session should be 401"
echo "Smoke test passed"
