#!/usr/bin/env bash
# SPDX-License-Identifier: MIT
# From WSL2: runs e2e/windows-exe.test.js against build/'s amd64 exe, then the
# windows-test job's start step from the CI workflow (go build replaced by a
# copy of that exe). Same directory as smoke-windows.sh, to add no firewall rules.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
command -v powershell.exe >/dev/null || { echo "error: needs Windows (WSL2)" >&2; exit 1; }
WIN_TEMP="$(cd /mnt/c && cmd.exe /c 'echo %TEMP%' </dev/null | tr -d '\r')"
DIR="$(wslpath -u "$WIN_TEMP")/lanshare-smoke"
WIN_DIR="$(wslpath -w "$DIR")"
ps() { powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "$1" </dev/null | tr -d '\r'; }
cleanup() {
  ps "Get-Process LANShare -EA SilentlyContinue | Where-Object { \$_.Path -like '*lanshare-smoke*' } | Stop-Process -Force" || true
  for _ in 1 2 3 4 5; do rm -rf "$DIR" 2>/dev/null && break; sleep 1; done
}
trap cleanup EXIT
rm -rf "$DIR"
mkdir -p "$DIR/src"
unzip -q "$ROOT/build/LANShare-windows-amd64.zip" LANShare.exe -d "$DIR/src"
cp "$DIR/src/LANShare.exe" "$DIR/LANShare.exe"
cp "$ROOT/e2e/windows-exe.test.js" "$DIR/exe.test.mjs"
ps "Set-Location '$WIN_DIR'; node --test --test-concurrency=1 --test-reporter=spec exe.test.mjs; exit \$LASTEXITCODE"

echo "CI step: Start LANShare.exe and ask it for its status"
rm "$DIR/LANShare.exe"
{
  echo "\$env:LANSHARE_TEST_PORT='8095'; \$env:LANSHARE_NO_FIREWALL='1'"
  echo "function go { Copy-Item src\\LANShare.exe LANShare.exe }"
  echo "try {"
  python3 "$ROOT/e2e/ci-step.py" "$ROOT/.github/workflows/macos.yml" "Start LANShare.exe and ask it for its status"
  echo "} catch { Write-Host \$_; exit 1 }"
} >"$DIR/step.ps1"
ps "Set-Location '$WIN_DIR'; & .\\step.ps1; exit \$LASTEXITCODE"
echo "CI step passed"
