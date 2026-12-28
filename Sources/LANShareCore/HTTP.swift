import Foundation

/// A parsed HTTP/1.x request.
public struct HTTPRequest: Equatable {
    public var method: String
    /// Request target without the query string, still percent encoded (e.g. "/app.js").
    public var path: String
    public var query: String?
    public var version: String
    /// Header fields in arrival order with their original names.
    public var headers: [(name: String, value: String)]
    public var body: Data

    public static let maxHeaderBytes = 16 * 1024
    public static let maxBodyBytes = 4 * 1024

    public init(method: String, path: String, query: String? = nil, version: String = "HTTP/1.1",
                headers: [(name: String, value: String)] = [], body: Data = Data()) {
        self.method = method
        self.path = path
        self.query = query
        self.version = version
        self.headers = headers
        self.body = body
    }

    /// First value of a header, matched case-insensitively.
    public func header(_ name: String) -> String? {
        let lower = name.lowercased()
        return headers.first { $0.name.lowercased() == lower }?.value
    }

    /// All cookies from every Cookie header.
    public var cookies: [String: String] {
        var result: [String: String] = [:]
        for field in headers where field.name.lowercased() == "cookie" {
            for (k, v) in Cookie.parse(field.value) where result[k] == nil {
                result[k] = v
            }
        }
        return result
    }

    /// Convenience: the complete request at the start of `data`, or nil when the
    /// data is incomplete or invalid. Use `HTTPParser.parse` to tell those apart.
    public static func parse(_ data: Data) -> HTTPRequest? {
        if case .complete(let request, _) = HTTPParser.parse(data) { return request }
        return nil
    }

    public static func == (lhs: HTTPRequest, rhs: HTTPRequest) -> Bool {
        lhs.method == rhs.method && lhs.path == rhs.path && lhs.query == rhs.query
            && lhs.version == rhs.version && lhs.body == rhs.body
            && lhs.headers.map { "\($0.name):\($0.value)" } == rhs.headers.map { "\($0.name):\($0.value)" }
    }
}

public enum HTTPParser {
    public enum Outcome: Equatable {
        /// A whole request; `consumed` bytes of the input belong to it.
        case complete(HTTPRequest, consumed: Int)
        /// More bytes are needed.
        case incomplete
        /// The request is malformed or too large; answer with this status and close.
        case invalid(status: Int)
    }

    public static func parse(_ data: Data) -> Outcome {
        let bytes = [UInt8](data)
        guard let headerEnd = findHeaderEnd(bytes) else {
            return bytes.count > HTTPRequest.maxHeaderBytes ? .invalid(status: 431) : .incomplete
        }
        if headerEnd > HTTPRequest.maxHeaderBytes { return .invalid(status: 431) }
        // Header bytes are ASCII in practice; Latin-1 never fails to decode.
        guard let head = String(bytes: bytes[0..<headerEnd], encoding: .isoLatin1) else { return .invalid(status: 400) }
        var lines = head.components(separatedBy: "\r\n")
        guard !lines.isEmpty else { return .invalid(status: 400) }
        let requestLine = lines.removeFirst()
        let parts = requestLine.split(separator: " ", omittingEmptySubsequences: false)
        guard parts.count == 3 else { return .invalid(status: 400) }
        let method = String(parts[0])
        let target = String(parts[1])
        let version = String(parts[2])
        guard !method.isEmpty, method.allSatisfy({ $0.isASCII && $0.isUppercase }) else { return .invalid(status: 400) }
        guard version == "HTTP/1.1" || version == "HTTP/1.0" else { return .invalid(status: 505) }
        guard target.hasPrefix("/") else { return .invalid(status: 400) }

        var headers: [(name: String, value: String)] = []
        for line in lines {
            guard let colon = line.firstIndex(of: ":") else { return .invalid(status: 400) }
            let name = String(line[line.startIndex..<colon])
            guard !name.isEmpty, !name.contains(" "), !name.contains("\t") else { return .invalid(status: 400) }
            let value = line[line.index(after: colon)...].trimmingCharacters(in: CharacterSet(charactersIn: " \t"))
            headers.append((name: name, value: value))
        }
        if headers.contains(where: { $0.name.lowercased() == "transfer-encoding" }) {
            return .invalid(status: 501)
        }
        var length = 0
        let lengths = headers.filter { $0.name.lowercased() == "content-length" }.map { $0.value }
        if let first = lengths.first {
            guard Set(lengths).count == 1, !first.isEmpty, first.allSatisfy({ $0.isASCII && $0.isNumber }),
                  first.count <= 10, let n = Int(first) else { return .invalid(status: 400) }
            if n > HTTPRequest.maxBodyBytes { return .invalid(status: 413) }
            length = n
        }
        let bodyStart = headerEnd + 4
        guard bytes.count >= bodyStart + length else { return .incomplete }
        let body = Data(bytes[bodyStart..<(bodyStart + length)])

        var path = target
        var query: String?
        if let q = target.firstIndex(of: "?") {
            path = String(target[target.startIndex..<q])
            query = String(target[target.index(after: q)...])
        }
        if let hash = path.firstIndex(of: "#") { path = String(path[path.startIndex..<hash]) }
        let request = HTTPRequest(method: method, path: path, query: query, version: version, headers: headers, body: body)
        return .complete(request, consumed: bodyStart + length)
    }

    /// Index of the "\r\n\r\n" that ends the header block.
    private static func findHeaderEnd(_ b: [UInt8]) -> Int? {
        guard b.count >= 4 else { return nil }
        var i = 0
        while i + 3 < b.count {
            if b[i] == 13 && b[i + 1] == 10 && b[i + 2] == 13 && b[i + 3] == 10 { return i }
            i += 1
        }
        return nil
    }
}

public enum Cookie {
    /// Parses a Cookie header value: "a=1; b=2". Quoted values are unquoted.
    public static func parse(_ header: String) -> [String: String] {
        var result: [String: String] = [:]
        for part in header.split(separator: ";") {
            let pair = part.trimmingCharacters(in: .whitespaces)
            guard let eq = pair.firstIndex(of: "=") else { continue }
            let name = pair[pair.startIndex..<eq].trimmingCharacters(in: .whitespaces)
            var value = pair[pair.index(after: eq)...].trimmingCharacters(in: .whitespaces)
            if value.count >= 2, value.hasPrefix("\""), value.hasSuffix("\"") {
                value = String(value.dropFirst().dropLast())
            }
            guard !name.isEmpty, result[name] == nil else { continue }
            result[name] = value
        }
        return result
    }
}

public struct HTTPResponse: Equatable {
    public var status: Int
    public var headers: [(name: String, value: String)]
    public var body: Data

    public init(status: Int, headers: [(name: String, value: String)] = [], body: Data = Data()) {
        self.status = status
        self.headers = headers
        self.body = body
    }

    public func header(_ name: String) -> String? {
        let lower = name.lowercased()
        return headers.first { $0.name.lowercased() == lower }?.value
    }

    public static func json(_ status: Int, _ object: [String: Any], headers: [(name: String, value: String)] = []) -> HTTPResponse {
        let data = (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data("{}".utf8)
        return HTTPResponse(status: status,
                            headers: [("Content-Type", "application/json; charset=utf-8"), ("Cache-Control", "no-store")] + headers,
                            body: data)
    }

    public static func text(_ status: Int, _ text: String) -> HTTPResponse {
        HTTPResponse(status: status, headers: [("Content-Type", "text/plain; charset=utf-8"), ("Cache-Control", "no-store")], body: Data(text.utf8))
    }

    /// Wire bytes. Adds Content-Length (except for 101/204/304) and Connection: close
    /// (except for 101) unless already present. `includeBody: false` is for HEAD.
    public func serialize(includeBody: Bool = true) -> Data {
        var head = "HTTP/1.1 \(status) \(HTTPResponse.reason(status))\r\n"
        var fields = headers
        let noBody = status == 101 || status == 204 || status == 304 || (100..<200).contains(status)
        if !noBody && header("Content-Length") == nil {
            fields.append(("Content-Length", String(body.count)))
        }
        if status != 101 && header("Connection") == nil {
            fields.append(("Connection", "close"))
        }
        for field in fields {
            // Never let a value break the header block.
            let value = field.value.replacingOccurrences(of: "\r", with: "").replacingOccurrences(of: "\n", with: "")
            head += "\(field.name): \(value)\r\n"
        }
        head += "\r\n"
        var out = Data(head.utf8)
        if includeBody && !noBody { out.append(body) }
        return out
    }

    public static func == (lhs: HTTPResponse, rhs: HTTPResponse) -> Bool {
        lhs.status == rhs.status && lhs.body == rhs.body
            && lhs.headers.map { "\($0.name):\($0.value)" } == rhs.headers.map { "\($0.name):\($0.value)" }
    }

    public static func reason(_ status: Int) -> String {
        switch status {
        case 101: return "Switching Protocols"
        case 200: return "OK"
        case 204: return "No Content"
        case 304: return "Not Modified"
        case 400: return "Bad Request"
        case 401: return "Unauthorized"
        case 403: return "Forbidden"
        case 404: return "Not Found"
        case 405: return "Method Not Allowed"
        case 408: return "Request Timeout"
        case 413: return "Payload Too Large"
        case 415: return "Unsupported Media Type"
        case 426: return "Upgrade Required"
        case 429: return "Too Many Requests"
        case 431: return "Request Header Fields Too Large"
        case 500: return "Internal Server Error"
        case 501: return "Not Implemented"
        case 503: return "Service Unavailable"
        case 505: return "HTTP Version Not Supported"
        default: return "Status"
        }
    }
}
