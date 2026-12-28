import XCTest
@testable import LANShareCore

final class PasswordManagerTests: XCTestCase {
    func testPasswordFormatIsEasyToType() {
        var seen = Set<String>()
        for _ in 0..<500 {
            let p = PasswordManager.randomPassword()
            let parts = p.split(separator: "-")
            XCTAssertEqual(parts.count, 3, p)
            XCTAssertTrue(Words.list.contains(String(parts[0])), p)
            XCTAssertTrue(Words.list.contains(String(parts[1])), p)
            XCTAssertNotEqual(parts[0], parts[1])
            XCTAssertEqual(parts[2].count, 2)
            XCTAssertTrue(parts[2].allSatisfy { PasswordManager.digits.contains($0) }, "no 0 or 1: \(p)")
            XCTAssertEqual(p, p.lowercased())
            seen.insert(p)
        }
        XCTAssertGreaterThan(seen.count, 450, "passwords should be random")
    }

    func testWordListIsCleanAndLargeEnough() {
        XCTAssertEqual(Words.list.count, 256)
        XCTAssertEqual(Set(Words.list).count, Words.list.count)
        for word in Words.list {
            XCTAssertTrue(word.allSatisfy { $0 >= "a" && $0 <= "z" }, word)
            XCTAssertLessThanOrEqual(word.count, 8, word)
        }
    }

    func testExpiresExactly24HoursAfterCreation() {
        let clock = TestClock()
        let pm = PasswordManager(clock: clock.function)
        let c = pm.current
        XCTAssertEqual(c.createdAt, clock.now)
        XCTAssertEqual(c.expiresAt.timeIntervalSince(c.createdAt), 24 * 60 * 60)
        XCTAssertEqual(c.generation, 1)
    }

    func testStaysTheSameBeforeExpiry() {
        let clock = TestClock()
        let pm = PasswordManager(clock: clock.function)
        let first = pm.current
        clock.advance(24 * 60 * 60 - 1)
        XCTAssertEqual(pm.current, first)
        XCTAssertTrue(pm.verify(first.password))
    }

    func testAutoRenewsAfterExpiryAndNotifies() {
        let clock = TestClock()
        var counter = 0
        let pm = PasswordManager(clock: clock.function, generator: { counter += 1; return "word-test-\(counter)" })
        let first = pm.current
        var notified: [PasswordManager.Current] = []
        pm.addObserver { notified.append($0) }
        clock.advance(24 * 60 * 60)
        // The old password no longer works, even before anyone read `current`.
        XCTAssertFalse(pm.verify(first.password))
        let second = pm.current
        XCTAssertNotEqual(second.password, first.password)
        XCTAssertEqual(second.generation, 2)
        XCTAssertEqual(second.createdAt, clock.now)
        XCTAssertEqual(second.expiresAt, clock.now.addingTimeInterval(24 * 60 * 60))
        XCTAssertEqual(notified, [second])
        XCTAssertTrue(pm.verify(second.password))
    }

    func testManualRenewChangesPasswordAndNotifies() {
        let clock = TestClock()
        let pm = PasswordManager(clock: clock.function)
        let first = pm.current
        var count = 0
        pm.addObserver { _ in count += 1 }
        clock.advance(60)
        let second = pm.renew()
        XCTAssertNotEqual(first.password, second.password)
        XCTAssertEqual(second.generation, first.generation + 1)
        XCTAssertEqual(second.expiresAt, clock.now.addingTimeInterval(24 * 60 * 60))
        XCTAssertEqual(count, 1)
        XCTAssertFalse(pm.verify(first.password))
    }

    func testRenewNeverRepeatsPassword() {
        var calls = 0
        let pm = PasswordManager(generator: { calls += 1; return calls < 4 ? "same-same-22" : "other-word-33" })
        XCTAssertEqual(pm.current.password, "same-same-22")
        XCTAssertEqual(pm.renew().password, "other-word-33")
    }

    func testVerifyIgnoresCaseSpacesAndDashes() {
        let pm = PasswordManager(generator: { "maple-river-42" })
        XCTAssertTrue(pm.verify("maple-river-42"))
        XCTAssertTrue(pm.verify("Maple River 42"))
        XCTAssertTrue(pm.verify(" mapleriver42 "))
        XCTAssertTrue(pm.verify("MAPLE-RIVER-42"))
        XCTAssertFalse(pm.verify("maple-river-43"))
        XCTAssertFalse(pm.verify("maple-river"))
        XCTAssertFalse(pm.verify(""))
        XCTAssertFalse(pm.verify("   "))
    }

    func testRemovedObserverIsNotCalled() {
        let pm = PasswordManager()
        var count = 0
        let id = pm.addObserver { _ in count += 1 }
        pm.removeObserver(id)
        pm.renew()
        XCTAssertEqual(count, 0)
    }

    func testRenewInvalidatesAllSessions() {
        let clock = TestClock()
        let pm = PasswordManager(clock: clock.function)
        let store = SessionStore()
        let router = Router(passwords: pm, sessions: store, limiter: RateLimiter(clock: clock.function), webRoot: nil)
        let a = store.create(generation: pm.current.generation)
        let b = store.create(generation: pm.current.generation)
        XCTAssertTrue(router.isSessionValid(a))
        XCTAssertTrue(router.isSessionValid(b))
        pm.renew()
        XCTAssertFalse(router.isSessionValid(a))
        XCTAssertFalse(router.isSessionValid(b))
        XCTAssertEqual(store.count, 0)
    }

    func testExpiryInvalidatesAllSessions() {
        let clock = TestClock()
        let pm = PasswordManager(clock: clock.function)
        let store = SessionStore()
        let router = Router(passwords: pm, sessions: store, limiter: RateLimiter(clock: clock.function), webRoot: nil)
        let token = store.create(generation: pm.current.generation)
        clock.advance(24 * 60 * 60 - 10)
        XCTAssertTrue(router.isSessionValid(token))
        clock.advance(10)
        XCTAssertFalse(router.isSessionValid(token))
    }
}

final class SessionStoreTests: XCTestCase {
    func testTokensAre32ByteHexAndUnique() {
        let store = SessionStore()
        var seen = Set<String>()
        for _ in 0..<200 {
            let t = store.create(generation: 1)
            XCTAssertEqual(t.count, 64)
            XCTAssertTrue(t.allSatisfy { "0123456789abcdef".contains($0) }, t)
            seen.insert(t)
        }
        XCTAssertEqual(seen.count, 200)
    }

    func testValidityIsTiedToGeneration() {
        let store = SessionStore()
        let t = store.create(generation: 3)
        XCTAssertTrue(store.isValid(t, generation: 3))
        XCTAssertFalse(store.isValid(t, generation: 4))
        XCTAssertFalse(store.isValid(nil, generation: 3))
        XCTAssertFalse(store.isValid("abc", generation: 3))
        store.remove(t)
        XCTAssertFalse(store.isValid(t, generation: 3))
    }

    func testSessionCountIsBounded() {
        let store = SessionStore(maxSessions: 3)
        for _ in 0..<10 { _ = store.create(generation: 1) }
        XCTAssertEqual(store.count, 3)
    }
}
