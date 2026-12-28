# LANShare

Free and open source (MIT license). Anyone may use, change and share it.

Share your Mac's whole screen with any phone, tablet or computer on the same
network. No app on the viewing side, no account, no cloud: open a URL in a
browser, type the password, and watch.

- Menu bar app for macOS 13 or later (no Dock icon).
- Streams the main display, at most 1920 pixels wide, as H.264. Over the plain
  `http://` LAN address the page plays it in a `<video>` element (Media Source
  Extensions); secure pages such as `http://localhost` on the Mac itself decode
  it with WebCodecs. Browsers that can do neither, or fail to decode, get JPEG
  images (up to 10 per second).
- Goes straight from the Mac to the browser over the local network. Nothing
  leaves your network.
- One easy-to-type password (for example `maple-river-42`), valid for 24 hours.
- View only: viewers cannot control the Mac.

## Install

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

## Use

Click the menu bar icon. The menu shows:

- **The URL**, by IP address (`http://192.168.1.23:8080`) and by name
  (`http://Your-Mac.local:8080`). Click one to copy it.
- **The password** and when it expires. Click it to copy it.
- **Copy URL**, **Copy Password**, **New Password**, the number of viewers,
  **Open Web Page** and **Quit**.

On the other device (same Wi-Fi or wired network):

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

- **Local network only.** The Mac serves the page directly; there is no relay
  and nothing is sent to the internet. Use it on networks you trust (home,
  office). On public Wi-Fi anyone on the same network can try to connect.
- **Plain HTTP.** Traffic between the Mac and the browser is not encrypted, so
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
| `web/` | The viewer page (plain ES modules, no build step) and its node tests. |
| `Resources/Info.plist` | App bundle metadata. |
| `.github/workflows/macos.yml` | CI: macOS 15 build, tests, app bundle and artifact; Linux `swift test`. |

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
