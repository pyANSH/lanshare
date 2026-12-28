import Foundation

/// The one shared password for the LAN viewer page.
///
/// A password looks like `maple-river-42`: two short words and a two digit number
/// (digits 2-9 only, so nothing can be mistaken for `l` or `O`). It is valid for
/// `validity` seconds (24 hours by default). When it has expired, the next access to
/// `current` (or `verify`) makes a new one. Every renewal, automatic or manual,
/// bumps `generation` and tells observers so that sessions and open sockets
/// tied to the old password can be ended.
public final class PasswordManager {
    public struct Current: Equatable {
        public let password: String
        public let createdAt: Date
        public let expiresAt: Date
        /// Increases by one with each new password. Sessions remember the generation
        /// they were created in and are only valid while it is current.
        public let generation: Int
    }

    public static let defaultValidity: TimeInterval = 24 * 60 * 60
    public static let digits: [Character] = ["2", "3", "4", "5", "6", "7", "8", "9"]

    public let validity: TimeInterval
    private let clock: () -> Date
    private let generate: () -> String
    private let lock = NSLock()
    private var state: Current
    private var observers: [Int: (Current) -> Void] = [:]
    private var nextObserverID = 0

    public init(
        clock: @escaping () -> Date = Date.init,
        validity: TimeInterval = PasswordManager.defaultValidity,
        generator: (() -> String)? = nil
    ) {
        self.clock = clock
        self.validity = validity
        let gen = generator ?? { PasswordManager.randomPassword() }
        self.generate = gen
        let now = clock()
        self.state = Current(password: gen(), createdAt: now, expiresAt: now.addingTimeInterval(validity), generation: 1)
    }

    /// The valid password. Renews it first if it has expired.
    public var current: Current {
        lock.lock()
        let now = clock()
        if now >= state.expiresAt {
            let renewed = makeNext(now: now)
            lock.unlock()
            notify(renewed)
            return renewed
        }
        let value = state
        lock.unlock()
        return value
    }

    /// Makes a new password right away. All sessions from the old one end.
    @discardableResult
    public func renew() -> Current {
        lock.lock()
        let renewed = makeNext(now: clock())
        lock.unlock()
        notify(renewed)
        return renewed
    }

    /// True when `input` matches the current, unexpired password. Case, spaces
    /// and dashes are ignored, so "Maple River 42" matches "maple-river-42".
    public func verify(_ input: String) -> Bool {
        let expected = PasswordManager.normalize(current.password)
        let given = PasswordManager.normalize(input)
        guard !given.isEmpty, given.utf8.count == expected.utf8.count else { return false }
        // Constant time over equal length inputs.
        var diff: UInt8 = 0
        for (a, b) in zip(given.utf8, expected.utf8) { diff |= a ^ b }
        return diff == 0
    }

    /// Calls `observer` after every renewal (on the thread that caused it).
    @discardableResult
    public func addObserver(_ observer: @escaping (Current) -> Void) -> Int {
        lock.lock()
        defer { lock.unlock() }
        nextObserverID += 1
        observers[nextObserverID] = observer
        return nextObserverID
    }

    public func removeObserver(_ id: Int) {
        lock.lock()
        observers[id] = nil
        lock.unlock()
    }

    public static func normalize(_ s: String) -> String {
        String(s.lowercased().unicodeScalars.filter { !CharacterSet.whitespacesAndNewlines.contains($0) && $0 != "-" && $0 != "_" }.map(Character.init))
    }

    public static func randomPassword() -> String {
        var rng = SystemRandomNumberGenerator()
        return randomPassword(using: &rng)
    }

    public static func randomPassword<R: RandomNumberGenerator>(using rng: inout R) -> String {
        let first = Words.list.randomElement(using: &rng)!
        var second = Words.list.randomElement(using: &rng)!
        while second == first { second = Words.list.randomElement(using: &rng)! }
        let d1 = digits.randomElement(using: &rng)!
        let d2 = digits.randomElement(using: &rng)!
        return "\(first)-\(second)-\(d1)\(d2)"
    }

    // Must hold `lock`.
    private func makeNext(now: Date) -> Current {
        var password = generate()
        // Never hand out the same password twice in a row.
        var attempts = 0
        while password == state.password && attempts < 8 {
            password = generate()
            attempts += 1
        }
        state = Current(password: password, createdAt: now, expiresAt: now.addingTimeInterval(validity), generation: state.generation + 1)
        return state
    }

    private func notify(_ value: Current) {
        lock.lock()
        let list = observers.sorted { $0.key < $1.key }.map { $0.value }
        lock.unlock()
        for observer in list { observer(value) }
    }
}
