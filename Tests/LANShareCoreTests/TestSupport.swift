import Foundation
@testable import LANShareCore

/// A clock the test moves by hand.
final class TestClock {
    var now: Date
    init(_ start: Date = Date(timeIntervalSince1970: 1_800_000_000)) { now = start }
    func advance(_ seconds: TimeInterval) { now = now.addingTimeInterval(seconds) }
    var function: () -> Date { { [unowned self] in self.now } }
}

func request(_ method: String, _ path: String, headers: [(String, String)] = [], body: String = "") -> HTTPRequest {
    var all = headers.map { (name: $0.0, value: $0.1) }
    if !body.isEmpty { all.append((name: "Content-Length", value: String(body.utf8.count))) }
    return HTTPRequest(method: method, path: path, headers: all, body: Data(body.utf8))
}

func json(_ response: HTTPResponse) -> [String: Any] {
    (try? JSONSerialization.jsonObject(with: response.body)) as? [String: Any] ?? [:]
}

extension RouteResult {
    var isUpgrade: Bool {
        if case .upgradeWebSocket = self { return true }
        return false
    }
}
