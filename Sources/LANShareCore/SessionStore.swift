import Foundation

/// Logged-in browser sessions. A token is 32 random bytes as 64 hex characters.
/// Each session belongs to one password generation and stops being valid when
/// the password changes.
public final class SessionStore {
    private let lock = NSLock()
    private var sessions: [String: Int] = [:]
    public let maxSessions: Int

    public init(maxSessions: Int = 1000) {
        self.maxSessions = maxSessions
    }

    /// Creates a session for `generation` and returns its token.
    public func create(generation: Int) -> String {
        let token = SessionStore.randomToken()
        lock.lock()
        // Old generations are useless; drop them before adding.
        sessions = sessions.filter { $0.value == generation }
        if sessions.count >= maxSessions, let victim = sessions.keys.first {
            sessions[victim] = nil
        }
        sessions[token] = generation
        lock.unlock()
        return token
    }

    public func isValid(_ token: String?, generation: Int) -> Bool {
        guard let token = token, token.count == 64 else { return false }
        lock.lock()
        defer { lock.unlock() }
        return sessions[token] == generation
    }

    public func remove(_ token: String) {
        lock.lock()
        sessions[token] = nil
        lock.unlock()
    }

    public func removeAll() {
        lock.lock()
        sessions.removeAll()
        lock.unlock()
    }

    public var count: Int {
        lock.lock()
        defer { lock.unlock() }
        return sessions.count
    }

    public static func randomToken() -> String {
        var rng = SystemRandomNumberGenerator()
        var out = ""
        out.reserveCapacity(64)
        for _ in 0..<4 {
            let word = rng.next() as UInt64
            out += hex64(word)
        }
        return out
    }

    private static func hex64(_ v: UInt64) -> String {
        let s = String(v, radix: 16)
        return String(repeating: "0", count: 16 - s.count) + s
    }
}
