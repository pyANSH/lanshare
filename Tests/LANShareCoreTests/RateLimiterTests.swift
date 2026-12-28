import XCTest
@testable import LANShareCore

final class RateLimiterTests: XCTestCase {
    var clock: TestClock!
    var pm: PasswordManager!
    var router: Router!

    override func setUp() {
        clock = TestClock()
        pm = PasswordManager(clock: clock.function, generator: { "maple-river-42" })
        router = Router(passwords: pm, sessions: SessionStore(), limiter: RateLimiter(maxFailures: 5, window: 300, clock: clock.function), webRoot: nil)
    }

    func login(_ password: String, ip: String) -> HTTPResponse {
        router.handle(request("POST", "/api/login", headers: [("Content-Type", "application/json")], body: "{\"password\":\"\(password)\"}"), clientIP: ip).response
    }

    func testFiveWrongPasswordsLockTheIP() {
        for i in 0..<5 {
            XCTAssertEqual(login("wrong-\(i)", ip: "10.0.0.5").status, 401)
            clock.advance(10)
        }
        let blocked = login("wrong", ip: "10.0.0.5")
        XCTAssertEqual(blocked.status, 429)
        XCTAssertEqual(json(blocked)["error"] as? String, "rate_limited")
        let retry = Int(blocked.header("Retry-After") ?? "")
        XCTAssertNotNil(retry)
        // Locked at the fifth failure, 10 s ago.
        XCTAssertEqual(retry, 290)
        XCTAssertEqual(json(blocked)["retryAfter"] as? Int, 290)
    }

    func testCorrectPasswordIsAlsoRefusedWhileLocked() {
        for _ in 0..<5 { _ = login("nope", ip: "10.0.0.5") }
        let r = login("maple-river-42", ip: "10.0.0.5")
        XCTAssertEqual(r.status, 429)
        XCTAssertNil(r.header("Set-Cookie"))
    }

    func testOtherIPsAreUnaffected() {
        for _ in 0..<5 { _ = login("nope", ip: "10.0.0.5") }
        XCTAssertEqual(login("nope", ip: "10.0.0.6").status, 401)
        XCTAssertEqual(login("maple-river-42", ip: "10.0.0.7").status, 204)
    }

    func testLockEndsWhenTheWindowPasses() {
        for _ in 0..<5 { _ = login("nope", ip: "10.0.0.5") }
        clock.advance(299)
        let r = login("maple-river-42", ip: "10.0.0.5")
        XCTAssertEqual(r.status, 429)
        XCTAssertEqual(r.header("Retry-After"), "1")
        clock.advance(1)
        XCTAssertEqual(login("maple-river-42", ip: "10.0.0.5").status, 204)
    }

    func testFailuresOutsideTheWindowDoNotCount() {
        for _ in 0..<4 { _ = login("nope", ip: "10.0.0.5") }
        clock.advance(301)
        XCTAssertEqual(login("nope", ip: "10.0.0.5").status, 401)
        XCTAssertEqual(login("nope", ip: "10.0.0.5").status, 401)
        XCTAssertEqual(login("maple-river-42", ip: "10.0.0.5").status, 204)
    }

    func testRetryAfterCountsDown() {
        let limiter = RateLimiter(maxFailures: 5, window: 300, clock: clock.function)
        XCTAssertNil(limiter.retryAfter("a"))
        for i in 0..<5 { XCTAssertEqual(limiter.recordFailure("a"), i == 4) }
        XCTAssertEqual(limiter.retryAfter("a"), 300)
        clock.advance(100.5)
        XCTAssertEqual(limiter.retryAfter("a"), 200)
        limiter.recordSuccess("a")
        XCTAssertEqual(limiter.retryAfter("a"), 200, "success must not lift an active lock")
        clock.advance(200)
        XCTAssertNil(limiter.retryAfter("a"))
    }

    func testIPv6CountedPerSlash64() {
        XCTAssertEqual(RateLimiter.clientKey("fe80::1%en0"), "fe80:0:0:0::/64")
        XCTAssertEqual(RateLimiter.clientKey("2001:db8:1:2::a"), RateLimiter.clientKey("2001:0db8:0001:0002:ffff::b"))
        XCTAssertNotEqual(RateLimiter.clientKey("2001:db8:1:2::a"), RateLimiter.clientKey("2001:db8:1:3::a"))
        XCTAssertEqual(RateLimiter.clientKey("::ffff:192.168.1.5"), "192.168.1.5")
        XCTAssertEqual(RateLimiter.clientKey("10.0.0.5"), "10.0.0.5")
        let limiter = RateLimiter(maxFailures: 5, window: 300, clock: clock.function)
        for i in 0..<5 { limiter.recordFailure("2001:db8:1:2::\(i + 1)") }
        XCTAssertNotNil(limiter.retryAfter("2001:db8:1:2::99"), "other address in same /64 is locked")
        XCTAssertNil(limiter.retryAfter("2001:db8:1:3::1"))
    }

    func testGlobalBudgetSlowsEveryone() {
        let limiter = RateLimiter(maxFailures: 5, maxGlobalFailures: 10, window: 300, clock: clock.function)
        for i in 0..<10 { limiter.recordFailure("10.0.1.\(i)") }
        XCTAssertEqual(limiter.retryAfter("10.0.9.9"), 300, "fresh address must wait too")
        clock.advance(300)
        XCTAssertNil(limiter.retryAfter("10.0.9.9"))
    }
}
