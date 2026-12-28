#!/usr/bin/env bash
# SPDX-License-Identifier: MIT
# Live check from WSL2 on a Windows PC: runs the built LANShare.exe on Windows
# and watches its screen with Edge through Playwright (e2e/windows-live.test.js).
# Needs the logged-in Windows desktop and Node.js on Windows.
# LANSHARE_TEST_PORT: 8095.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if ! command -v powershell.exe >/dev/null; then
  echo "SKIP: powershell.exe not found, this check needs Windows (WSL2)"
  exit 0
fi
fail() { echo "error: $*" >&2; exit 1; }
PORT="${LANSHARE_TEST_PORT:-8095}"
ZIP="$ROOT/build/LANShare-windows-amd64.zip"
[[ -f "$ZIP" ]] || "$ROOT/scripts/build-windows.sh"
[[ -d "$ROOT/e2e/node_modules/playwright" ]] || (cd "$ROOT/e2e" && PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm ci --no-audit --no-fund)

ps() { powershell.exe -NoProfile -NonInteractive -Command "\$ProgressPreference='SilentlyContinue'; $1" </dev/null | tr -d '\r'; }
quoted() { printf "'%s'" "${1//\'/\'\'}"; } # a PowerShell string literal

WIN_TEMP="$(cd /mnt/c && cmd.exe /c 'echo %TEMP%' </dev/null | tr -d '\r')"
# Always the same path: Windows Firewall keeps rules per program path, and a new
# folder on every run would pile them up.
DIR="$(wslpath -u "$WIN_TEMP")/lanshare-smoke"
WIN_DIR="$(wslpath -w "$DIR")"
PID=""
running() { [[ "$(ps "if (Get-Process -Id $PID -ErrorAction SilentlyContinue) { 'yes' }")" == yes ]]; }
cleanup() {
  if [[ -n "$PID" ]] && running; then taskkill.exe /F /PID "$PID" >/dev/null 2>&1 || true; fi
  for _ in 1 2 3 4 5; do rm -rf "$DIR" 2>/dev/null && break; sleep 1; done
}
# Any answer means something else (perhaps another run of this check) holds the port.
if curl -s -m 2 -o /dev/null "http://127.0.0.1:$PORT/"; then fail "port $PORT is already in use"; fi
trap cleanup EXIT

rm -rf "$DIR"
mkdir "$DIR"
unzip -q "$ZIP" LANShare.exe -d "$DIR"

PID="$(ps "\$env:LANSHARE_TEST_PORT='$PORT'; \$env:LANSHARE_NO_FIREWALL='1'; \
\$env:LANSHARE_TEST_PASSWORD_FILE=$(quoted "$WIN_DIR\\password.txt"); \
(Start-Process -FilePath $(quoted "$WIN_DIR\\LANShare.exe") -PassThru).Id")"
[[ "$PID" =~ ^[0-9]+$ ]] || fail "LANShare.exe did not start: $PID"

IP="$(ps "(Find-NetRoute -RemoteIPAddress 1.1.1.1 | Select-Object -First 1).IPAddress")"
[[ "$IP" =~ ^[0-9]+(\.[0-9]+){3}$ ]] || fail "no LAN IPv4 address on Windows: $IP"

# As seen from Windows itself.
for host in 127.0.0.1 "$IP"; do
  answer="$(ps "foreach (\$i in 1..40) { try { (Invoke-WebRequest -UseBasicParsing -TimeoutSec 2 'http://${host}:$PORT/api/status').Content; break } catch { Start-Sleep -Milliseconds 250 } }")"
  [[ "$answer" == *'"authenticated":false'* ]] || fail "no /api/status on $host:$PORT: $answer"
  echo "Windows: http://$host:$PORT/api/status $answer"
done
echo "Listening:"
ps "Get-NetTCPConnection -State Listen -OwningProcess $PID | ForEach-Object { '  ' + \$_.LocalAddress + ':' + \$_.LocalPort }"

# The browser runs on Windows too: WSL cannot open the PC's own LAN address.
[[ -n "$(ps "(Get-Command node -ErrorAction SilentlyContinue).Source")" ]] || fail "Node.js is needed on Windows"
mkdir "$DIR/node_modules"
cp -r "$ROOT/e2e/node_modules/playwright" "$ROOT/e2e/node_modules/playwright-core" "$DIR/node_modules/"
cp "$ROOT/e2e/windows-live.test.js" "$DIR/live.test.mjs"
ps "Set-Location $(quoted "$WIN_DIR"); \$env:LIVE_IP='$IP'; \$env:LIVE_PORT='$PORT'; \
\$env:LIVE_PASSWORD_FILE=$(quoted "$WIN_DIR\\password.txt"); \
node --test --test-concurrency=1 --test-reporter=spec live.test.mjs; exit \$LASTEXITCODE" || fail "the live browser test failed"

# Without /F, taskkill asks the window to close: the same path as Quit.
taskkill.exe /PID "$PID" </dev/null | tr -d '\r'
for _ in $(seq 1 20); do
  running || { PID=""; break; }
  sleep 0.5
done
[[ -z "$PID" ]] || fail "LANShare.exe did not quit"
echo "Windows smoke test passed"
