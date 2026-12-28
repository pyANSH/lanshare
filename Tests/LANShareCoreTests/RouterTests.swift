import XCTest
@testable import LANShareCore

final class RouterTests: XCTestCase {
    var clock: TestClock!
    var pm: PasswordManager!
    var router: Router!
    var webDir: URL!

    override func setUpWithError() throws {
        clock = TestClock()
        pm = PasswordManager(clock: clock.function, generator: { "maple-river-42" })
        webDir = FileManager.default.temporaryDirectory.appendingPathComponent("lanshare-web-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: webDir.appendingPathComponent("sub"), withIntermediateDirectories: true)
        try Data("<!doctype html><title>x</title>".utf8).write(to: webDir.appendingPathComponent("index.html"))
        try Data("export const a = 1;".utf8).write(to: webDir.appendingPathComponent("app.js"))
        try Data("export const b = 2;".utf8).write(to: webDir.appendingPathComponent("lib.js"))
        try Data("body{}".utf8).write(to: webDir.appendingPathComponent("style.css"))
        try Data("secret".utf8).write(to: webDir.appendingPathComponent(".hidden"))
        try Data("nested".utf8).write(to: webDir.appendingPathComponent("sub/file.txt"))
        try Data("outside".utf8).write(to: webDir.deletingLastPathComponent().appendingPathComponent("lanshare-outside-\(webDir.lastPathComponent).txt"))
        router = Router(passwords: pm, sessions: SessionStore(), limiter: RateLimiter(clock: clock.function), webRoot: webDir)
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(at: webDir)
        try? FileManager.default.removeItem(at: webDir.deletingLastPathComponent().appendingPathComponent("lanshare-outside-\(webDir.lastPathComponent).txt"))
    }

    func login(_ password: String, ip: String = "192.168.1.20") -> HTTPResponse {
        router.handle(request("POST", "/api/login", headers: [("Host", "192.168.1.10:8080"), ("Content-Type", "application/json")],
                              body: "{\"password\":\"\(password)\"}"), clientIP: ip).response
    }

    func token(from response: HTTPResponse) -> String? {
        guard let cookie = response.header("Set-Cookie") else { return nil }
        return Cookie.parse(cookie)[Router.cookieName]
    }

    func loggedInToken() -> String {
        let t = token(from: login("maple-river-42"))
        XCTAssertNotNil(t)
        return t ?? ""
    }

    func wsRequest(cookie: String?, origin: String? = "http://192.168.1.10:8080") -> HTTPRequest {
        var headers: [(String, String)] = [
            ("Host", "192.168.1.10:8080"),
            ("Upgrade", "websocket"),
            ("Connection", "keep-alive, Upgrade"),
            ("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ=="),
            ("Sec-WebSocket-Version", "13"),
        ]
        if let origin = origin { headers.append(("Origin", origin)) }
        if let cookie = cookie { headers.append(("Cookie", cookie)) }
        return request("GET", "/ws", headers: headers)
    }

    // MARK: C2 login

    func testCorrectPasswordReturns204AndSessionCookie() throws {
        let r = login("maple-river-42")
        XCTAssertEqual(r.status, 204)
        XCTAssertTrue(r.body.isEmpty)
        let cookie = try XCTUnwrap(r.header("Set-Cookie"))
        let regex = try NSRegularExpression(pattern: "^lanshare_session=[0-9a-f]{64}; HttpOnly; SameSite=Strict; Path=/$")
        XCTAssertNotNil(regex.firstMatch(in: cookie, range: NSRange(cookie.startIndex..., in: cookie)), cookie)
        XCTAssertNotEqual(token(from: r), token(from: login("maple-river-42")), "every login gets a new random token")
    }

    func testPasswordIsCaseAndDashInsensitive() {
        XCTAssertEqual(login("Maple River 42").status, 204)
    }

    func testWrongPasswordReturns401WithoutCookie() {
        let r = login("maple-river-43")
        XCTAssertEqual(r.status, 401)
        XCTAssertNil(r.header("Set-Cookie"))
        XCTAssertEqual(json(r)["error"] as? String, "wrong_password")
    }

    func testExpiredPasswordReturns401() {
        var n = 0
        let pm2 = PasswordManager(clock: clock.function, generator: { n += 1; return n == 1 ? "maple-river-42" : "other-word-55" })
        let r2 = Router(passwords: pm2, sessions: SessionStore(), limiter: RateLimiter(clock: clock.function), webRoot: nil)
        clock.advance(24 * 60 * 60)
        let resp = r2.handle(request("POST", "/api/login", body: "{\"password\":\"maple-river-42\"}"), clientIP: "1.2.3.4").response
        XCTAssertEqual(resp.status, 401)
        XCTAssertNil(resp.header("Set-Cookie"))
        XCTAssertEqual(r2.handle(request("POST", "/api/login", body: "{\"password\":\"other-word-55\"}"), clientIP: "1.2.3.4").response.status, 204)
    }

    func testMalformedLoginBodyIs400() {
        let r = router.handle(request("POST", "/api/login", body: "password=x"), clientIP: "1.1.1.1").response
        XCTAssertEqual(r.status, 400)
        XCTAssertEqual(router.handle(request("GET", "/api/login"), clientIP: "1.1.1.1").response.status, 405)
    }

    func testCrossOriginLoginIsRefused() {
        let r = router.handle(request("POST", "/api/login", headers: [("Host", "192.168.1.10:8080"), ("Origin", "http://evil.example")],
                                      body: "{\"password\":\"maple-river-42\"}"), clientIP: "1.1.1.1").response
        XCTAssertEqual(r.status, 403)
        XCTAssertNil(r.header("Set-Cookie"))
    }

    func testLogoutClearsSession() {
        let t = loggedInToken()
        let r = router.handle(request("POST", "/api/logout", headers: [("Cookie", "lanshare_session=\(t)")]), clientIP: "1.1.1.1").response
        XCTAssertEqual(r.status, 204)
        XCTAssertTrue(r.header("Set-Cookie")?.contains("Max-Age=0") ?? false)
        XCTAssertFalse(router.isSessionValid(t))
    }

    // MARK: C4 status and WebSocket

    func testStatusWithoutCookie() {
        let r = router.handle(request("GET", "/api/status"), clientIP: "1.1.1.1").response
        XCTAssertEqual(r.status, 200)
        XCTAssertEqual(r.header("Content-Type"), "application/json; charset=utf-8")
        let body = json(r)
        XCTAssertEqual(body["authenticated"] as? Bool, false)
        XCTAssertTrue(body["expiresAt"] is NSNull)
    }

    func testStatusWithBadCookie() {
        let r = router.handle(request("GET", "/api/status", headers: [("Cookie", "lanshare_session=\(String(repeating: "a", count: 64))")]), clientIP: "1.1.1.1").response
        XCTAssertEqual(json(r)["authenticated"] as? Bool, false)
    }

    func testStatusWithValidCookie() {
        let t = loggedInToken()
        let r = router.handle(request("GET", "/api/status", headers: [("Cookie", "theme=dark; lanshare_session=\(t)")]), clientIP: "1.1.1.1").response
        let body = json(r)
        XCTAssertEqual(body["authenticated"] as? Bool, true)
        XCTAssertEqual(body["expiresAt"] as? Int, Int(pm.current.expiresAt.timeIntervalSince1970))
    }

    func testWebSocketWithoutCookieIs401() {
        let r = router.handle(wsRequest(cookie: nil), clientIP: "1.1.1.1")
        XCTAssertFalse(r.isUpgrade)
        XCTAssertEqual(r.response.status, 401)
        XCTAssertEqual(router.handle(wsRequest(cookie: "lanshare_session=nope"), clientIP: "1.1.1.1").response.status, 401)
    }

    func testWebSocketWithValidCookieUpgrades() {
        let t = loggedInToken()
        let r = router.handle(wsRequest(cookie: "lanshare_session=\(t)"), clientIP: "1.1.1.1")
        guard case .upgradeWebSocket(let sessionToken, let response) = r else { return XCTFail("expected upgrade, got \(r.response.status)") }
        XCTAssertEqual(sessionToken, t)
        XCTAssertEqual(response.status, 101)
        // Example from RFC 6455 section 1.3.
        XCTAssertEqual(response.header("Sec-WebSocket-Accept"), "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=")
        let wire = String(decoding: response.serialize(), as: UTF8.self)
        XCTAssertTrue(wire.hasPrefix("HTTP/1.1 101 Switching Protocols\r\n"))
        XCTAssertTrue(wire.contains("Upgrade: websocket\r\n"))
        XCTAssertTrue(wire.contains("Connection: Upgrade\r\n"))
        XCTAssertFalse(wire.contains("Content-Length"))
        XCTAssertTrue(wire.hasSuffix("\r\n\r\n"))
    }

    func testWebSocketAfterRenewIs401() {
        let t = loggedInToken()
        pm.renew()
        XCTAssertEqual(router.handle(wsRequest(cookie: "lanshare_session=\(t)"), clientIP: "1.1.1.1").response.status, 401)
    }

    func testWebSocketFromOtherOriginIsRefused() {
        let t = loggedInToken()
        let r = router.handle(wsRequest(cookie: "lanshare_session=\(t)", origin: "http://192.168.1.99:3000"), clientIP: "1.1.1.1")
        XCTAssertFalse(r.isUpgrade)
        XCTAssertEqual(r.response.status, 403)
    }

    func testPlainGetOnWsWithCookieNeedsUpgrade() {
        let t = loggedInToken()
        let r = router.handle(request("GET", "/ws", headers: [("Cookie", "lanshare_session=\(t)")]), clientIP: "1.1.1.1")
        XCTAssertEqual(r.response.status, 426)
    }

    // MARK: static files

    func testServesIndexAndAssetsWithContentTypes() {
        let index = router.handle(request("GET", "/"), clientIP: "1").response
        XCTAssertEqual(index.status, 200)
        XCTAssertEqual(index.header("Content-Type"), "text/html; charset=utf-8")
        XCTAssertEqual(String(decoding: index.body, as: UTF8.self), "<!doctype html><title>x</title>")
        XCTAssertNotNil(index.header("Content-Security-Policy"))
        XCTAssertEqual(router.handle(request("GET", "/app.js"), clientIP: "1").response.header("Content-Type"), "text/javascript; charset=utf-8")
        XCTAssertEqual(router.handle(request("GET", "/lib.js"), clientIP: "1").response.status, 200)
        XCTAssertEqual(router.handle(request("GET", "/style.css"), clientIP: "1").response.header("Content-Type"), "text/css; charset=utf-8")
        XCTAssertEqual(router.handle(request("GET", "/sub/file.txt"), clientIP: "1").response.status, 200)
        XCTAssertEqual(router.handle(request("GET", "/missing.js"), clientIP: "1").response.status, 404)
        XCTAssertEqual(router.handle(request("POST", "/app.js"), clientIP: "1").response.status, 405)
    }

    func testNoPathTraversal() {
        let outside = "lanshare-outside-\(webDir.lastPathComponent).txt"
        for path in ["/../\(outside)", "/%2e%2e/\(outside)", "/sub/../../\(outside)", "/..%2f\(outside)",
                     "/.hidden", "/sub/..%5c..%5c\(outside)", "/%00", "/sub", "/./index.html"] {
            let r = router.handle(request("GET", path), clientIP: "1").response
            XCTAssertEqual(r.status, 404, path)
        }
    }

    func testNoWebRootGives404() {
        let r = Router(passwords: pm, sessions: SessionStore(), limiter: RateLimiter(), webRoot: nil)
        XCTAssertEqual(r.handle(request("GET", "/"), clientIP: "1").response.status, 404)
    }
}
