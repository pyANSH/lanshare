import XCTest
@testable import LANShareCore

final class HTTPTests: XCTestCase {
    func testParsesRequestLineHeadersAndBody() throws {
        let raw = "POST /api/login?x=1 HTTP/1.1\r\nHost: 192.168.1.10:8080\r\ncontent-type: application/json\r\nCONTENT-LENGTH: 26\r\nCookie: a=1; lanshare_session=abc\r\n\r\n{\"password\":\"maple-river\"}"
        guard case .complete(let r, let consumed) = HTTPParser.parse(Data(raw.utf8)) else { return XCTFail() }
        XCTAssertEqual(consumed, raw.utf8.count)
        XCTAssertEqual(r.method, "POST")
        XCTAssertEqual(r.path, "/api/login")
        XCTAssertEqual(r.query, "x=1")
        XCTAssertEqual(r.version, "HTTP/1.1")
        XCTAssertEqual(r.header("Content-Type"), "application/json")
        XCTAssertEqual(r.header("host"), "192.168.1.10:8080")
        XCTAssertEqual(String(decoding: r.body, as: UTF8.self), "{\"password\":\"maple-river\"}")
        XCTAssertEqual(r.cookies["lanshare_session"], "abc")
        XCTAssertEqual(r.cookies["a"], "1")
        XCTAssertEqual(HTTPRequest.parse(Data(raw.utf8)), r)
    }

    func testIncompleteHeadersAndBody() {
        XCTAssertEqual(HTTPParser.parse(Data("GET / HTTP/1.1\r\nHost: x\r\n".utf8)), .incomplete)
        XCTAssertEqual(HTTPParser.parse(Data("POST /api/login HTTP/1.1\r\nContent-Length: 10\r\n\r\nabc".utf8)), .incomplete)
        XCTAssertNil(HTTPRequest.parse(Data("GET / HTTP/1.1\r\n".utf8)))
    }

    func testPipelinedLeftoverIsNotConsumed() {
        let first = "GET /ws HTTP/1.1\r\nHost: x\r\n\r\n"
        let data = Data((first + "\u{81}\u{05}").utf8)
        guard case .complete(_, let consumed) = HTTPParser.parse(data) else { return XCTFail() }
        XCTAssertEqual(consumed, first.utf8.count)
    }

    func testLimits() {
        let bigHeader = "GET / HTTP/1.1\r\nX: " + String(repeating: "a", count: 17 * 1024) + "\r\n\r\n"
        XCTAssertEqual(HTTPParser.parse(Data(bigHeader.utf8)), .invalid(status: 431))
        let endless = "GET / HTTP/1.1\r\nX: " + String(repeating: "a", count: 17 * 1024)
        XCTAssertEqual(HTTPParser.parse(Data(endless.utf8)), .invalid(status: 431))
        XCTAssertEqual(HTTPParser.parse(Data("POST / HTTP/1.1\r\nContent-Length: 4097\r\n\r\n".utf8)), .invalid(status: 413))
        let okBody = "POST / HTTP/1.1\r\nContent-Length: 4096\r\n\r\n" + String(repeating: "b", count: 4096)
        if case .complete(let r, _) = HTTPParser.parse(Data(okBody.utf8)) { XCTAssertEqual(r.body.count, 4096) } else { XCTFail() }
    }

    func testRejectsMalformedRequests() {
        for raw in ["GET /\r\n\r\n", "get / HTTP/1.1\r\n\r\n", "GET / HTTP/1.1\r\nNoColon\r\n\r\n",
                    "GET example.com HTTP/1.1\r\n\r\n", "POST / HTTP/1.1\r\nContent-Length: -1\r\n\r\n",
                    "POST / HTTP/1.1\r\nContent-Length: 1\r\nContent-Length: 2\r\n\r\nab", "GET / HTTP/1.1\r\nBad Name: x\r\n\r\n"] {
            guard case .invalid = HTTPParser.parse(Data(raw.utf8)) else { return XCTFail(raw) }
        }
        XCTAssertEqual(HTTPParser.parse(Data("GET / HTTP/2.0\r\n\r\n".utf8)), .invalid(status: 505))
        XCTAssertEqual(HTTPParser.parse(Data("POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n".utf8)), .invalid(status: 501))
    }

    func testCookieParser() {
        let c = Cookie.parse(" a=1;b = 2 ; lanshare_session=\"q\"; empty=; junk; a=dup")
        XCTAssertEqual(c["a"], "1")
        XCTAssertEqual(c["b"], "2")
        XCTAssertEqual(c["lanshare_session"], "q")
        XCTAssertEqual(c["empty"], "")
        XCTAssertNil(c["junk"])
        XCTAssertEqual(Cookie.parse(""), [:])
        let r = HTTPRequest(method: "GET", path: "/", headers: [(name: "Cookie", value: "x=1"), (name: "cookie", value: "y=2")])
        XCTAssertEqual(r.cookies, ["x": "1", "y": "2"])
    }

    func testResponseSerializer() {
        let r = HTTPResponse(status: 200, headers: [("Content-Type", "text/plain")], body: Data("hi".utf8))
        XCTAssertEqual(String(decoding: r.serialize(), as: UTF8.self),
                       "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 2\r\nConnection: close\r\n\r\nhi")
        XCTAssertEqual(String(decoding: r.serialize(includeBody: false), as: UTF8.self),
                       "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 2\r\nConnection: close\r\n\r\n")
        let noContent = HTTPResponse(status: 204, headers: [("Set-Cookie", "a=b")])
        XCTAssertEqual(String(decoding: noContent.serialize(), as: UTF8.self), "HTTP/1.1 204 No Content\r\nSet-Cookie: a=b\r\nConnection: close\r\n\r\n")
        let injected = HTTPResponse(status: 200, headers: [("X", "a\r\nEvil: 1")])
        XCTAssertFalse(String(decoding: injected.serialize(), as: UTF8.self).contains("\r\nEvil"))
        let j = HTTPResponse.json(429, ["error": "rate_limited", "retryAfter": 12], headers: [("Retry-After", "12")])
        XCTAssertEqual(String(decoding: j.body, as: UTF8.self), "{\"error\":\"rate_limited\",\"retryAfter\":12}")
        XCTAssertEqual(j.header("retry-after"), "12")
    }
}
