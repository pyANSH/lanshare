import Foundation

public enum RouteResult: Equatable {
    case response(HTTPResponse)
    /// Valid WebSocket upgrade from a logged-in browser. Send `response` (101)
    /// and then speak WebSocket on the connection.
    case upgradeWebSocket(sessionToken: String, response: HTTPResponse)

    public var response: HTTPResponse {
        switch self {
        case .response(let r): return r
        case .upgradeWebSocket(_, let r): return r
        }
    }
}

/// Maps HTTP requests to responses: the JSON API, the WebSocket upgrade and the
/// static web page. Holds no sockets, so it is fully testable.
public final class Router {
    public static let cookieName = "lanshare_session"

    public let passwords: PasswordManager
    public let sessions: SessionStore
    public let limiter: RateLimiter
    public let webRoot: URL?

    public init(passwords: PasswordManager, sessions: SessionStore, limiter: RateLimiter, webRoot: URL?) {
        self.passwords = passwords
        self.sessions = sessions
        self.limiter = limiter
        self.webRoot = webRoot?.standardizedFileURL
        passwords.addObserver { [weak sessions] _ in sessions?.removeAll() }
    }

    /// True when `token` belongs to a session of the current password.
    public func isSessionValid(_ token: String?) -> Bool {
        sessions.isValid(token, generation: passwords.current.generation)
    }

    public func sessionToken(_ request: HTTPRequest) -> String? {
        request.cookies[Router.cookieName]
    }

    public func handle(_ request: HTTPRequest, clientIP: String) -> RouteResult {
        switch request.path {
        case "/api/status":
            guard request.method == "GET" || request.method == "HEAD" else { return .response(methodNotAllowed("GET")) }
            return .response(status(request))
        case "/api/login":
            guard request.method == "POST" else { return .response(methodNotAllowed("POST")) }
            return .response(login(request, clientIP: clientIP))
        case "/api/logout":
            guard request.method == "POST" else { return .response(methodNotAllowed("POST")) }
            return .response(logout(request))
        case "/ws":
            return upgrade(request)
        default:
            guard request.method == "GET" || request.method == "HEAD" else { return .response(methodNotAllowed("GET, HEAD")) }
            return .response(staticFile(request.path))
        }
    }

    // MARK: API

    private func status(_ request: HTTPRequest) -> HTTPResponse {
        let token = sessionToken(request)
        let current = passwords.current
        let authenticated = sessions.isValid(token, generation: current.generation)
        let expires: Any = authenticated ? Int(current.expiresAt.timeIntervalSince1970) : NSNull()
        return .json(200, ["authenticated": authenticated, "expiresAt": expires])
    }

    private func login(_ request: HTTPRequest, clientIP: String) -> HTTPResponse {
        if let wait = limiter.retryAfter(clientIP) {
            return .json(429, ["error": "rate_limited", "retryAfter": wait], headers: [("Retry-After", String(wait))])
        }
        if let origin = request.header("Origin"), !sameOrigin(origin, request) {
            return .json(403, ["error": "bad_origin"])
        }
        guard let object = (try? JSONSerialization.jsonObject(with: request.body)) as? [String: Any],
              let password = object["password"] as? String else {
            return .json(400, ["error": "bad_request"])
        }
        guard passwords.verify(password) else {
            limiter.recordFailure(clientIP)
            return .json(401, ["error": "wrong_password"])
        }
        limiter.recordSuccess(clientIP)
        let token = sessions.create(generation: passwords.current.generation)
        return HTTPResponse(status: 204, headers: [
            ("Set-Cookie", "\(Router.cookieName)=\(token); HttpOnly; SameSite=Strict; Path=/"),
            ("Cache-Control", "no-store"),
        ])
    }

    private func logout(_ request: HTTPRequest) -> HTTPResponse {
        if let token = sessionToken(request) { sessions.remove(token) }
        return HTTPResponse(status: 204, headers: [
            ("Set-Cookie", "\(Router.cookieName)=; HttpOnly; SameSite=Strict; Path=/; Max-Age=0"),
            ("Cache-Control", "no-store"),
        ])
    }

    private func upgrade(_ request: HTTPRequest) -> RouteResult {
        guard request.method == "GET" else { return .response(methodNotAllowed("GET")) }
        guard let token = sessionToken(request), isSessionValid(token) else {
            return .response(.json(401, ["error": "unauthorized"]))
        }
        // Stop other web pages on the network from opening the stream in the user's browser.
        if let origin = request.header("Origin"), !sameOrigin(origin, request) {
            return .response(.json(403, ["error": "bad_origin"]))
        }
        guard let key = WebSocket.handshakeKey(request) else {
            return .response(HTTPResponse(status: 426, headers: [("Upgrade", "websocket"), ("Sec-WebSocket-Version", "13")]))
        }
        return .upgradeWebSocket(sessionToken: token, response: WebSocket.handshakeResponse(key: key))
    }

    /// Origin "http://host:port" must name the same host:port the request was sent to.
    func sameOrigin(_ origin: String, _ request: HTTPRequest) -> Bool {
        guard let host = request.header("Host")?.lowercased() else { return false }
        let lower = origin.lowercased()
        return lower == "http://\(host)" || lower == "https://\(host)"
    }

    private func methodNotAllowed(_ allow: String) -> HTTPResponse {
        var r = HTTPResponse.text(405, "Method Not Allowed")
        r.headers.append(("Allow", allow))
        return r
    }

    // MARK: Static files

    public static let contentTypes: [String: String] = [
        "html": "text/html; charset=utf-8",
        "js": "text/javascript; charset=utf-8",
        "mjs": "text/javascript; charset=utf-8",
        "css": "text/css; charset=utf-8",
        "json": "application/json; charset=utf-8",
        "svg": "image/svg+xml",
        "png": "image/png",
        "ico": "image/x-icon",
        "webmanifest": "application/manifest+json",
        "txt": "text/plain; charset=utf-8",
    ]

    static let securityHeaders: [(name: String, value: String)] = [
        ("X-Content-Type-Options", "nosniff"),
        ("Referrer-Policy", "no-referrer"),
        ("X-Frame-Options", "DENY"),
        ("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; media-src 'self' blob:; connect-src 'self' ws: wss:; style-src 'self' 'unsafe-inline'; script-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"),
    ]

    /// Resolves a URL path to a file inside `webRoot`, or nil if it is not allowed.
    public func resolveStaticPath(_ urlPath: String) -> URL? {
        guard let root = webRoot else { return nil }
        guard let decoded = urlPath.removingPercentEncoding else { return nil }
        var relative = decoded
        if relative == "/" || relative.isEmpty { relative = "/index.html" }
        guard relative.hasPrefix("/"), !relative.contains("\0"), !relative.contains("\\") else { return nil }
        let components = relative.split(separator: "/", omittingEmptySubsequences: true)
        guard !components.isEmpty else { return nil }
        for part in components {
            // Rejects "..", "." and hidden files such as .DS_Store.
            if part.hasPrefix(".") { return nil }
        }
        var url = root
        for part in components { url.appendPathComponent(String(part)) }
        let resolved = url.standardizedFileURL.resolvingSymlinksInPath()
        let rootResolved = root.resolvingSymlinksInPath()
        let rootPath = rootResolved.path.hasSuffix("/") ? rootResolved.path : rootResolved.path + "/"
        guard resolved.path.hasPrefix(rootPath) else { return nil }
        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: resolved.path, isDirectory: &isDir), !isDir.boolValue else { return nil }
        return resolved
    }

    private func staticFile(_ path: String) -> HTTPResponse {
        guard let url = resolveStaticPath(path), let data = try? Data(contentsOf: url) else {
            var r = HTTPResponse.text(404, "Not Found")
            r.headers += Router.securityHeaders
            return r
        }
        let type = Router.contentTypes[url.pathExtension.lowercased()] ?? "application/octet-stream"
        return HTTPResponse(status: 200, headers: [("Content-Type", type), ("Cache-Control", "no-cache")] + Router.securityHeaders, body: data)
    }
}
