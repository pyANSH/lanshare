# LANShare

Free and open source (MIT license). Anyone may use, change and share it.

Share your Mac's or Windows PC's screen with any phone, tablet or computer on the same
network. No app on the viewing side, no account, no cloud: open a URL in a
browser, type the password, and watch.

- Menu bar app for macOS 13 or later (no Dock icon), and tray app for Windows
  10 (1809 or later) and Windows 11, x64 and ARM64. Both serve the same page.
- Streams the main display, at most 1920 pixels wide, as H.264. Over the plain
  `http://` LAN address the page plays it in a `<video>` element (Media Source
  Extensions); secure pages such as `http://localhost` on the sharing computer itself decode
  it with WebCodecs. Browsers that can do neither, or fail to decode, get JPEG
  images (up to 10 per second).
- Goes straight from the computer to the browser over the local network. Nothing
  leaves your network.
- One easy-to-type password (for example `maple-river-42`), valid for 24 hours.
- View only: viewers cannot control the computer.

## Install on macOS

1. Download `LANShare.zip` from the repo's **Releases** page (or from the
   latest **Build and test** workflow run, artifact **LANShare**, which holds
   another `LANShare.zip` inside), or build it yourself (see below).
2. Unzip it and move `LANShare.app` to `/Applications`. It runs on Apple
   Silicon and Intel Macs.
3. The app is unsigned (no Apple Developer ID, only the ad hoc signature
   Apple Silicon needs to run it) and not notarized, so the first time **right-click
   LANShare.app → Open → Open**. (On macOS 15 and later, if there is no Open
   button: try to open it once, then go to System Settings → Privacy & Security
   and click **Open Anyway**. Or in Terminal:
   `xattr -dr com.apple.quarantine /Applications/LANShare.app`.)

LANShare appears as a screen icon in the menu bar.

## Allow Screen Recording

macOS only lets an app capture the screen after you allow it.

1. On first launch LANShare explains this and offers **Open System Settings**
   (also in the menu: **Open Screen Recording Settings…**).
2. In System Settings → Privacy & Security → Screen Recording, turn on
   **LANShare**.
3. Quit and reopen LANShare (menu: **Quit and Reopen LANShare**). macOS
   applies the permission only after a restart of the app.

While permission is missing the menu bar icon shows a warning triangle.
Because the app is signed ad hoc, macOS may ask again after you install a new
build.

macOS may also ask to allow LANShare to find devices on your local network.
Allow it, otherwise other devices cannot reach the page.

## Install on Windows

1. Download `LANShare-windows-amd64.zip` (most PCs) or
   `LANShare-windows-arm64.zip` (ARM PCs) from the **Releases** page (or the
   **LANShare-windows** artifact of a **Build and test** run, which holds both
   zips), or build it yourself (see below).
2. Unzip it, put the folder where you want to keep it and run `LANShare.exe`.
   There is no installer.
3. The app is unsigned, so SmartScreen may say "Windows protected your PC":
   click **More info → Run anyway**.
4. The first start adds a Windows Firewall rule named **LANShare** that lets
   other devices connect on **Private** networks. Windows asks for
   administrator rights for this (the prompt names "Windows Command Line" /
   netsh): click **Yes**. If you say no, LANShare tells you what to do and does
   not ask again at the next start; the tray menu then has **Windows Firewall
   may block viewers…** to try again. If Windows Security asks about LANShare,
   tick **Private networks** and click **Allow access**. The rule belongs to the
   program's location: after moving the folder LANShare asks once more.

**Your Wi-Fi must be a Private network.** On a network Windows treats as
**Public**, the rule does not apply and other devices cannot open the page.
For a network you trust: **Settings → Network & internet → Wi-Fi →** your
network's **properties → Private network** (for a cable: **Network & internet →
Ethernet → Private network**).

Windows needs no screen recording permission. LANShare shares the primary
display.

### Using the tray icon

LANShare is an icon next to the clock (it may be under the **^** arrow). Click
it, with either button, for the menu:

- **The URLs**, by IP address (`http://192.168.1.23:8080`) and by name
  (`http://your-pc.local:8080`). Click one to copy it.
- **Password: … (expires 14:05)**. Click it to copy the password.
- **Copy URL**, **Copy Password**, **New Password**, the number of viewers,
  **Open Web Page** and **Quit**.

If the screen cannot be captured, the menu says why at the top. Only one
LANShare runs at a time. Its log is `%LOCALAPPDATA%\LANShare\lanshare.log`.

The port, the password rules and the viewer limit are the same as on the Mac
(below). The PC is announced over mDNS as `_http._tcp` ("LANShare on <PC
name>").

## Use on macOS

Click the menu bar icon. The menu shows:

- **The URL**, by IP address (`http://192.168.1.23:8080`) and by name
  (`http://Your-Mac.local:8080`). Click one to copy it.
- **The password** and when it expires. Click it to copy it.
- **Copy URL**, **Copy Password**, **New Password**, the number of viewers,
  **Open Web Page** and **Quit**.

## View on another device

On the other device (same Wi-Fi or wired network), whichever system shares:

1. Open the URL in a browser. The IP address URL works everywhere; the
   `.local` name works on Apple devices, Windows 10+ and most Linux desktops.
2. Enter the password. Case, spaces and dashes do not matter.
3. The screen appears. Use **Fullscreen** to fill the viewing device's screen
   (on iPhone Safari it opens the video's own fullscreen player; it is hidden
   where the browser has no fullscreen at all)
   and **Log out** to stop.

Capture runs only while at least one viewer is connected. Up to 16 viewers can
watch at once.

The server uses port 8080, or the next free port up to 8090. It is also
advertised over Bonjour as `_http._tcp` ("LANShare on <your Mac>"), so Bonjour
browsers can find it.

## Security notes

- **Local network only.** The computer serves the page directly; there is no relay
  and nothing is sent to the internet. Use it on networks you trust (home,
  office). On public Wi-Fi anyone on the same network can try to connect.
- **Plain HTTP.** Traffic between the computer and the browser is not encrypted, so
  someone who can sniff your local network could see the stream and the
  password. Do not share sensitive screens on untrusted networks.
- **Password.** One random password, valid for 24 hours. After it expires a new
  one is made automatically and every logged-in viewer is disconnected and must
  log in again. **New Password** does the same immediately; use it to cut off
  everybody.
- **Rate limit.** After 5 wrong passwords from one IP address within 5 minutes,
  that address is blocked from logging in for 5 minutes.
- **Sessions.** Logging in sets an `HttpOnly`, `SameSite=Strict` cookie with a
  random 256-bit token. The stream only starts for a valid session, and the
  server refuses WebSocket and login requests from other web sites (Origin
  check).
- **View only.** Viewers receive video and nothing else; there is no remote
  control, file access or audio.

## Build from source

Requirements: macOS 13+ with Xcode 15 or later (Swift 5.9+). Node.js 18+ for
the web page tests.

```sh
swift build                 # debug build
swift test                  # unit tests (LANShareCore)
scripts/build-app.sh        # build/LANShare.app (ad hoc signed) and build/LANShare.zip
(cd web && node --test)        # web page tests
```

For Windows: Go 1.26+ (cross-compiles from Linux, macOS or Windows; no C
compiler), plus `zip` for the build script.

```sh
go test ./...               # unit and server tests
scripts/build-windows.sh    # build/LANShare-windows-{amd64,arm64}.zip
e2e/run-go.sh               # Chromium against the Go server (needs ffmpeg, node; Linux)
scripts/smoke-windows.sh    # WSL2 on a Windows PC with Node.js: runs the real exe, watched by Edge
```

`VERSION=1.2.3 scripts/build-windows.sh` sets the version.

`scripts/build-app.sh` builds a universal binary (arm64 + x86_64) when the
toolchain can, assembles `build/LANShare.app` with the web page in
`Contents/Resources/web`, signs it ad hoc and zips it. `UNIVERSAL=0` builds for
the current architecture only; `VERSION=1.2.3` sets the app version.
`scripts/smoke-test.sh` starts the built app and checks its HTTP API.

To run the debug build directly: `LANSHARE_WEB_DIR=$PWD/web swift run LANShare`
(Screen Recording permission then applies to the terminal app).

### Layout

| Path | What |
| --- | --- |
| `Sources/LANShareCore` | Platform-neutral logic, Foundation only: password, sessions, rate limit, HTTP parser and router, WebSocket, frame format. Builds and tests on Linux too. |
| `Sources/LANShare` | The macOS app: menu bar, Network.framework server, Bonjour, ScreenCaptureKit capture, VideoToolbox H.264, JPEG fallback. |
| `Tests/LANShareCoreTests` | XCTest unit tests. |
| `internal/core` | Go port of `LANShareCore` and the server, used on Windows. |
| `internal/capture` | Windows screen capture (DXGI, GDI fallback), Media Foundation H.264, JPEG. |
| `internal/mdns` | mDNS responder. |
| `cmd/lanshare` | The Windows tray app. |
| `cmd/harness`, `e2e/` | Test server fed from files, and browser tests. |
| `web/` | The viewer page (plain ES modules, no build step) and its node tests. |
| `embed.go`, `go.mod` | Embeds `web/` into the Windows executable; Go module. |
| `Resources/Info.plist` | App bundle metadata. |
| `.github/workflows/macos.yml` | CI: macOS 15 build, tests and app bundle; Linux `swift test`; Go checks and Windows zips; tests and a start of the exe on Windows; releases on `v*` tags. |

### Protocol

- `GET /api/status` → `{"authenticated": bool, "expiresAt": unixSeconds | null}`
- `POST /api/login` `{"password": "..."}` → `204` + session cookie, `401
  {"error":"wrong_password"}`, or `429 {"error":"rate_limited","retryAfter":s}`
  with `Retry-After`.
- `POST /api/logout` → `204`, clears the cookie.
- `GET /ws` (WebSocket, needs the session cookie). The server first sends
  `{"type":"hello","width":w,"height":h,"codec":"avc1.6400.."}` (the last two
  digits are the H.264 level for that size); the browser
  answers `{"type":"mode","mode":"h264"|"jpeg"}`. Binary messages: byte 0 type
  (1 avcC config, 2 H.264 key frame, 3 H.264 delta frame, 4 JPEG), bytes 1-8
  timestamp in microseconds (big-endian), then the payload. When the password
  changes the server closes the socket with code 4001 `session_ended`.

## License

MIT. See [LICENSE](LICENSE).
