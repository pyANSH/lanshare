// Linux stand-in for Sources/LANShare/StreamServer.swift (which needs Network.framework).
// Compiled together with Sources/LANShareCore: router, sessions, password, rate limit,
// WebSocket framing, viewer queue and web/ are the product's; only sockets and the
// video source (files instead of ScreenCaptureKit/VideoToolbox) are replaced.
// Port 8080: the app. Port 8081: test control (password, renew, clock, modes).
import Foundation
import Glibc

let env = ProcessInfo.processInfo.environment
let lock = NSLock()
var clockOffset: TimeInterval = 0
var seenModes: [String] = []
let clock: () -> Date = { lock.lock(); defer { lock.unlock() }; return Date().addingTimeInterval(clockOffset) }

let passwords = PasswordManager(clock: clock)
let router = Router(passwords: passwords, sessions: SessionStore(), limiter: RateLimiter(clock: clock),
                    webRoot: URL(fileURLWithPath: env["WEB_DIR"]!, isDirectory: true))

// H.264 annex B (with access unit delimiters) -> avcC + AVCC access units.
func loadH264(_ path: String) -> (config: Data, units: [(key: Bool, data: Data)]) {
    let b = [UInt8](FileManager.default.contents(atPath: path)!)
    var starts: [(at: Int, body: Int)] = []
    var i = 0
    while i + 3 <= b.count {
        if b[i] == 0 && b[i + 1] == 0 && b[i + 2] == 1 {
            starts.append((i > 0 && b[i - 1] == 0 ? i - 1 : i, i + 3)); i += 3
        } else { i += 1 }
    }
    var sps: [Data] = [], pps: [Data] = []
    var units: [(key: Bool, data: Data)] = []
    var current = Data(), key = false
    for (n, s) in starts.enumerated() {
        let end = n + 1 < starts.count ? starts[n + 1].at : b.count
        let nal = Data(b[s.body..<end])
        switch nal.first! & 0x1F {
        case 9: if !current.isEmpty { units.append((key, current)) }; current = Data(); key = false
        case 7: if sps.isEmpty { sps = [nal] }
        case 8: if pps.isEmpty { pps = [nal] }
        default:
            if nal.first! & 0x1F == 5 { key = true }
            let len = UInt32(nal.count)
            current.append(contentsOf: [UInt8(len >> 24), UInt8(len >> 16 & 255), UInt8(len >> 8 & 255), UInt8(len & 255)])
            current.append(nal)
        }
    }
    if !current.isEmpty { units.append((key, current)) }
    return (AVCDecoderConfig.build(sps: sps, pps: pps)!, units)
}

let video = loadH264(env["H264_FILE"]!)
let jpeg = FileManager.default.contents(atPath: env["JPEG_FILE"]!)!

func readSome(_ fd: Int32) -> Data? {
    var buf = [UInt8](repeating: 0, count: 16384)
    let n = recv(fd, &buf, buf.count, 0)
    return n > 0 ? Data(buf[0..<n]) : nil
}

@discardableResult
func writeAll(_ fd: Int32, _ data: Data) -> Bool {
    let b = [UInt8](data)
    var off = 0
    while off < b.count {
        let n = b.withUnsafeBytes { send(fd, $0.baseAddress! + off, b.count - off, Int32(MSG_NOSIGNAL)) }
        if n <= 0 { return false }
        off += n
    }
    return true
}

func stream(_ fd: Int32, token: String, leftover: Data) {
    var queue = ViewerQueue()
    var inbox = leftover
    var index = 0
    var ts: UInt64 = 1
    queue.pushControl(WebSocket.encodeText(ControlMessage.hello(width: 640, height: 360,
        codec: StreamGeometry.codecString(width: 640, height: 360))))
    var modeKnown = false
    while true {
        while case .frame(let frame, let used) = WebSocket.decodeFrame(inbox) {
            inbox = Data(inbox.dropFirst(used))
            if frame.opcode == .close { return }
            if frame.opcode == .text, let mode = ControlMessage.parseMode(String(decoding: frame.payload, as: UTF8.self)) {
                lock.lock(); seenModes.append(mode.rawValue); lock.unlock()
                if queue.setMode(mode) { index = 0 }
                modeKnown = true
            }
        }
        if !router.isSessionValid(token) {
            writeAll(fd, WebSocket.encodeClose(code: 4001, reason: "session_ended"))
            return
        }
        if modeKnown {
            if queue.mode == .h264 {
                let unit = video.units[index % video.units.count]
                queue.offerH264(isKey: unit.key, timestamp: ts, payload: unit.data, config: video.config)
                index += 1
            } else {
                queue.offerJPEG(timestamp: ts, payload: jpeg)
            }
            ts += 100_000
        }
        while let message = queue.popFirst() { if !writeAll(fd, message) { return } }
        var p = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
        if poll(&p, 1, 100) > 0 {
            guard let more = readSome(fd) else { return }
            inbox.append(more)
        }
    }
}

func serveApp(_ fd: Int32, ip: String) {
    var buffer = Data()
    while true {
        guard let more = readSome(fd) else { return }
        buffer.append(more)
        switch HTTPParser.parse(buffer) {
        case .incomplete: continue
        case .invalid(let status):
            writeAll(fd, HTTPResponse.text(status, HTTPResponse.reason(status)).serialize()); return
        case .complete(let request, let consumed):
            switch router.handle(request, clientIP: ip) {
            case .response(let response):
                writeAll(fd, response.serialize(includeBody: request.method != "HEAD"))
            case .upgradeWebSocket(let token, let response):
                writeAll(fd, response.serialize())
                stream(fd, token: token, leftover: Data(buffer.dropFirst(consumed)))
            }
            return
        }
    }
}

func serveControl(_ fd: Int32) {
    guard let data = readSome(fd), let request = HTTPRequest.parse(data) else { return }
    var body: [String: Any] = [:]
    switch request.path {
    case "/password": break
    case "/renew": passwords.renew()
    case "/advance": lock.lock(); clockOffset += Double(request.query ?? "0") ?? 0; lock.unlock()
    case "/modes": lock.lock(); body["modes"] = seenModes; seenModes = []; lock.unlock()
    default: break
    }
    body["password"] = passwords.current.password
    writeAll(fd, HTTPResponse.json(200, body).serialize())
}

func listenOn(_ port: UInt16, _ handler: @escaping (Int32, String) -> Void) {
    let server = socket(AF_INET, Int32(SOCK_STREAM.rawValue), 0)
    var one: Int32 = 1
    setsockopt(server, SOL_SOCKET, SO_REUSEADDR, &one, socklen_t(MemoryLayout<Int32>.size))
    var addr = sockaddr_in()
    addr.sin_family = sa_family_t(AF_INET)
    addr.sin_port = port.bigEndian
    let bound = withUnsafePointer(to: &addr) {
        $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(server, $0, socklen_t(MemoryLayout<sockaddr_in>.size)) }
    }
    precondition(bound == 0 && listen(server, 64) == 0, "cannot listen")
    Thread.detachNewThread {
        while true {
            var peer = sockaddr_in()
            var len = socklen_t(MemoryLayout<sockaddr_in>.size)
            let fd = withUnsafeMutablePointer(to: &peer) {
                $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { accept(server, $0, &len) }
            }
            if fd < 0 { continue }
            let ip = String(cString: inet_ntoa(peer.sin_addr))
            Thread.detachNewThread { handler(fd, ip); close(fd) }
        }
    }
}

listenOn(8080) { serveApp($0, ip: $1) }
listenOn(8081) { fd, _ in serveControl(fd) }
while true { sleep(1000) }
