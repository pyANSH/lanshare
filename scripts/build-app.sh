#!/usr/bin/env bash
# Builds build/LANShare.app (ad hoc signed) and build/LANShare.zip.
# Usage: scripts/build-app.sh            universal (arm64 + x86_64) when the toolchain can, else native
#        UNIVERSAL=0 scripts/build-app.sh native architecture only
#        VERSION=1.2.3 scripts/build-app.sh sets CFBundleShortVersionString
set -euo pipefail

fail() { echo "error: $*" >&2; exit 1; }

if [[ "$(uname -s)" != "Darwin" ]]; then
  fail "LANShare.app can only be built on macOS (this is $(uname -s)). Run this script on a Mac with Xcode 15 or later, or use the GitHub Actions workflow .github/workflows/macos.yml."
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

command -v swift >/dev/null 2>&1 || fail "swift not found. Install Xcode (or the Xcode command line tools)."
command -v codesign >/dev/null 2>&1 || fail "codesign not found. Install the Xcode command line tools: xcode-select --install"
[[ -f web/index.html ]] || fail "web/index.html is missing; the viewer page must be in $ROOT/web."
[[ -f Resources/Info.plist ]] || fail "Resources/Info.plist is missing."

BUILD="$ROOT/build"
APP="$BUILD/LANShare.app"
ZIP="$BUILD/LANShare.zip"

echo "==> Building LANShare (release)"
BIN_DIR=""
if [[ "${UNIVERSAL:-1}" != "0" ]]; then
  if swift build -c release --product LANShare --arch arm64 --arch x86_64; then
    BIN_DIR="$(swift build -c release --product LANShare --arch arm64 --arch x86_64 --show-bin-path)"
  else
    echo "warning: universal build failed (needs full Xcode); building for $(uname -m) only" >&2
  fi
fi
if [[ -z "$BIN_DIR" ]]; then
  swift build -c release --product LANShare
  BIN_DIR="$(swift build -c release --product LANShare --show-bin-path)"
fi
BIN="$BIN_DIR/LANShare"
[[ -x "$BIN" ]] || fail "built binary not found at $BIN"

echo "==> Assembling $APP"
rm -rf "$APP" "$ZIP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources/web"
cp "$BIN" "$APP/Contents/MacOS/LANShare"
cp Resources/Info.plist "$APP/Contents/Info.plist"
if [[ -n "${VERSION:-}" ]]; then
  /usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $VERSION" "$APP/Contents/Info.plist"
fi
plutil -lint "$APP/Contents/Info.plist" >/dev/null || fail "Info.plist is not valid"
printf 'APPL????' > "$APP/Contents/PkgInfo"
# Only what the browser needs: no tests, package.json, node_modules or dot files.
rsync -a --exclude 'test/' --exclude 'node_modules/' --exclude 'package.json' --exclude 'package-lock.json' --exclude '.*' \
  web/ "$APP/Contents/Resources/web/"
[[ -f "$APP/Contents/Resources/web/index.html" ]] || fail "web files were not copied"

echo "==> Signing (ad hoc)"
codesign --force --deep --sign - "$APP"
codesign --verify --deep --strict --verbose=2 "$APP"

echo "==> Zipping"
ditto -c -k --keepParent "$APP" "$ZIP"

echo "Built $APP"
echo "Built $ZIP"
lipo -info "$APP/Contents/MacOS/LANShare" || true
