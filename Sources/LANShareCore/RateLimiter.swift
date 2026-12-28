import Foundation

/// Counts wrong passwords per client IP. After `maxFailures` failures within
/// `window` seconds the IP is locked for `window` seconds; while locked every
/// login attempt (even with the right password) is refused with Retry-After.
///
/// IPv6 clients are counted per /64 network, since one device can pick many
/// addresses in its prefix. Across all clients at most `maxGlobalFailures`
/// wrong passwords are accepted per `window`; past that every login waits.
public final class RateLimiter {
    public let maxFailures: Int
    public let maxGlobalFailures: Int
    public let window: TimeInterval
    private var globalFailures: [Date] = []
    private let clock: () -> Date
    private let lock = NSLock()
    private var failures: [String: [Date]] = [:]
    private var lockedUntil: [String: Date] = [:]

    public init(maxFailures: Int = 5, maxGlobalFailures: Int = 100, window: TimeInterval = 300, clock: @escaping () -> Date = Date.init) {
        self.maxFailures = maxFailures
        self.maxGlobalFailures = maxGlobalFailures
        self.window = window
        self.clock = clock
    }

    /// Seconds the IP must still wait (rounded up, at least 1), or nil when it may try.
    public func retryAfter(_ address: String) -> Int? {
        lock.lock()
        defer { lock.unlock() }
        let now = clock()
        let ip = RateLimiter.clientKey(address)
        globalFailures.removeAll { now.timeIntervalSince($0) >= window }
        if globalFailures.count >= maxGlobalFailures, let oldest = globalFailures.first {
            return max(1, Int((oldest.addingTimeInterval(window).timeIntervalSince(now)).rounded(.up)))
        }
        guard let until = lockedUntil[ip] else { return nil }
        if now >= until {
            lockedUntil[ip] = nil
            failures[ip] = nil
            return nil
        }
        return max(1, Int((until.timeIntervalSince(now)).rounded(.up)))
    }

    /// Records a wrong password. Returns true if this failure locked the IP.
    @discardableResult
    public func recordFailure(_ address: String) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        let now = clock()
        let ip = RateLimiter.clientKey(address)
        prune(now: now)
        globalFailures.removeAll { now.timeIntervalSince($0) >= window }
        globalFailures.append(now)
        var list = (failures[ip] ?? []).filter { now.timeIntervalSince($0) < window }
        list.append(now)
        if list.count >= maxFailures {
            lockedUntil[ip] = now.addingTimeInterval(window)
            failures[ip] = nil
            return true
        }
        failures[ip] = list
        return false
    }

    /// Records a correct password: forgets earlier failures, but an active lock stays.
    public func recordSuccess(_ address: String) {
        lock.lock()
        defer { lock.unlock() }
        failures[RateLimiter.clientKey(address)] = nil
    }

    /// The key a client address is counted under: IPv4 (also IPv4-mapped IPv6)
    /// as is, IPv6 by its first 64 bits. Zone ids ("%en0") are ignored.
    public static func clientKey(_ address: String) -> String {
        var a = address.lowercased()
        if let percent = a.firstIndex(of: "%") { a = String(a[..<percent]) }
        if a.hasPrefix("[") && a.hasSuffix("]") { a = String(a.dropFirst().dropLast()) }
        guard a.contains(":") else { return a }
        if let last = a.split(separator: ":", omittingEmptySubsequences: false).last, last.contains(".") {
            return String(last) // ::ffff:192.168.1.5
        }
        let halves = a.components(separatedBy: "::")
        guard halves.count <= 2 else { return a }
        let head = halves[0].isEmpty ? [] : halves[0].split(separator: ":", omittingEmptySubsequences: false).map(String.init)
        let tail = halves.count == 2 && !halves[1].isEmpty ? halves[1].split(separator: ":", omittingEmptySubsequences: false).map(String.init) : []
        let missing = 8 - head.count - tail.count
        guard missing >= 0, halves.count == 2 || missing == 0 else { return a }
        let groups = head + Array(repeating: "0", count: missing) + tail
        let prefix = groups.prefix(4).map { g -> String in
            let trimmed = g.drop { $0 == "0" }
            return trimmed.isEmpty ? "0" : String(trimmed)
        }
        return prefix.joined(separator: ":") + "::/64"
    }

    // Must hold `lock`. Keeps memory bounded when many addresses try.
    private func prune(now: Date) {
        guard failures.count + lockedUntil.count > 1024 else { return }
        failures = failures.filter { $0.value.contains { now.timeIntervalSince($0) < window } }
        lockedUntil = lockedUntil.filter { $0.value > now }
    }
}
