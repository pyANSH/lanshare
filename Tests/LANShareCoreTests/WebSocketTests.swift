import XCTest
@testable import LANShareCore

final class WebSocketTests: XCTestCase {
    func testSHA1KnownVectors() {
        XCTAssertEqual(SHA1.hex(""), "da39a3ee5e6b4b0d3255bfef95601890afd80709")
        XCTAssertEqual(SHA1.hex("abc"), "a9993e364706816aba3e25717850c26c9cd0d89d")
        XCTAssertEqual(SHA1.hex("abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"), "84983e441c3bd26ebaae4aa1f95129e5e54670f1")
        XCTAssertEqual(SHA1.hex(String(repeating: "a", count: 1000)), "291e9a6c66994949b57ba5e650361e98fc36b1ba")
    }

    func testAcceptKeyMatchesRFC6455() {
        XCTAssertEqual(WebSocket.acceptKey("dGhlIHNhbXBsZSBub25jZQ=="), "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=")
    }

    func testServerFramesAreUnmaskedWithCorrectLengths() {
        let small = WebSocket.encodeFrame(opcode: .text, payload: Data("Hello".utf8))
        XCTAssertEqual([UInt8](small), [0x81, 0x05, 0x48, 0x65, 0x6c, 0x6c, 0x6f])

        let medium = WebSocket.encodeFrame(opcode: .binary, payload: Data(repeating: 7, count: 300))
        XCTAssertEqual([UInt8](medium.prefix(4)), [0x82, 126, 0x01, 0x2C])
        XCTAssertEqual(medium.count, 4 + 300)

        let large = WebSocket.encodeFrame(opcode: .binary, payload: Data(repeating: 1, count: 70_000))
        XCTAssertEqual([UInt8](large.prefix(10)), [0x82, 127, 0, 0, 0, 0, 0, 0x01, 0x11, 0x70])
        XCTAssertEqual(large.count, 10 + 70_000)

        let edge = WebSocket.encodeFrame(opcode: .binary, payload: Data(count: 125))
        XCTAssertEqual([UInt8](edge.prefix(2)), [0x82, 125])
        XCTAssertEqual([UInt8](WebSocket.encodeFrame(opcode: .binary, payload: Data(count: 65535)).prefix(4)), [0x82, 126, 0xFF, 0xFF])
        XCTAssertEqual([UInt8](WebSocket.encodeFrame(opcode: .binary, payload: Data(count: 65536)).prefix(2)), [0x82, 127])
    }

    func testDecodesMaskedClientFrame() {
        // RFC 6455 section 5.7: masked "Hello".
        let bytes: [UInt8] = [0x81, 0x85, 0x37, 0xfa, 0x21, 0x3d, 0x7f, 0x9f, 0x4d, 0x51, 0x58]
        XCTAssertEqual(WebSocket.decodeFrame(Data(bytes)), .frame(.init(opcode: .text, payload: Data("Hello".utf8)), consumed: 11))
        // Partial input.
        XCTAssertEqual(WebSocket.decodeFrame(Data(bytes.prefix(1))), .incomplete)
        XCTAssertEqual(WebSocket.decodeFrame(Data(bytes.prefix(6))), .incomplete)
        XCTAssertEqual(WebSocket.decodeFrame(Data(bytes.prefix(10))), .incomplete)
    }

    func testRoundTripMasked() {
        let payload = Data((0..<1000).map { UInt8($0 & 0xFF) })
        let wire = WebSocket.encodeFrame(opcode: .binary, payload: payload, mask: [1, 2, 3, 4])
        XCTAssertEqual(wire[1] & 0x80, 0x80)
        var extra = wire
        extra.append(contentsOf: [0x81])
        XCTAssertEqual(WebSocket.decodeFrame(extra), .frame(.init(opcode: .binary, payload: payload), consumed: wire.count))
    }

    func testUnmaskedClientFrameIsProtocolError() {
        let wire = WebSocket.encodeFrame(opcode: .text, payload: Data("x".utf8))
        XCTAssertEqual(WebSocket.decodeFrame(wire), .protocolError)
        XCTAssertEqual(WebSocket.decodeFrame(wire, requireMask: false), .frame(.init(opcode: .text, payload: Data("x".utf8)), consumed: wire.count))
    }

    func testBadFramesAreProtocolErrors() {
        XCTAssertEqual(WebSocket.decodeFrame(Data([0x83, 0x80, 0, 0, 0, 0])), .protocolError, "unknown opcode")
        XCTAssertEqual(WebSocket.decodeFrame(Data([0xC1, 0x80, 0, 0, 0, 0])), .protocolError, "RSV bit")
        XCTAssertEqual(WebSocket.decodeFrame(Data([0x09, 0x80, 0, 0, 0, 0])), .protocolError, "fragmented ping")
        XCTAssertEqual(WebSocket.decodeFrame(Data([0x82, 0xFF, 0, 0, 0, 0, 0x10, 0, 0, 0])), .protocolError, "too big")
    }

    func testCloseFrames() {
        let close = WebSocket.encodeClose(code: 4001, reason: "session_ended")
        XCTAssertEqual([UInt8](close.prefix(4)), [0x88, 15, 0x0F, 0xA1])
        guard case .frame(let f, _) = WebSocket.decodeFrame(close, requireMask: false) else { return XCTFail() }
        XCTAssertEqual(f.closeCode?.code, 4001)
        XCTAssertEqual(f.closeCode?.reason, "session_ended")
        let empty = WebSocket.Frame(opcode: .close, payload: Data())
        XCTAssertEqual(empty.closeCode?.code, 1005)
    }

    func testHandshakeValidation() {
        let good = HTTPRequest(method: "GET", path: "/ws", headers: [
            (name: "Upgrade", value: "WebSocket"), (name: "Connection", value: "Upgrade"),
            (name: "Sec-WebSocket-Version", value: "13"), (name: "Sec-WebSocket-Key", value: "dGhlIHNhbXBsZSBub25jZQ=="),
        ])
        XCTAssertEqual(WebSocket.handshakeKey(good), "dGhlIHNhbXBsZSBub25jZQ==")
        var badVersion = good
        badVersion.headers[2].value = "8"
        XCTAssertNil(WebSocket.handshakeKey(badVersion))
        var badKey = good
        badKey.headers[3].value = "short"
        XCTAssertNil(WebSocket.handshakeKey(badKey))
    }

    func testControlMessages() throws {
        let hello = ControlMessage.hello(width: 1920, height: 1080, codec: "avc1.640028")
        let obj = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(hello.utf8)) as? [String: Any])
        XCTAssertEqual(obj["type"] as? String, "hello")
        XCTAssertEqual(obj["width"] as? Int, 1920)
        XCTAssertEqual(obj["height"] as? Int, 1080)
        XCTAssertEqual(obj["codec"] as? String, "avc1.640028")
        XCTAssertEqual(ControlMessage.parseMode("{\"type\":\"mode\",\"mode\":\"jpeg\"}"), .jpeg)
        XCTAssertEqual(ControlMessage.parseMode("{\"type\":\"mode\",\"mode\":\"h264\"}"), .h264)
        XCTAssertNil(ControlMessage.parseMode("{\"type\":\"mode\",\"mode\":\"vp9\"}"))
        XCTAssertNil(ControlMessage.parseMode("{\"type\":\"other\"}"))
        XCTAssertNil(ControlMessage.parseMode("not json"))
    }
}

final class FrameTests: XCTestCase {
    func testFrameHeaderLayout() {
        for type in [FrameType.config, .key, .delta, .jpeg] {
            let data = FrameHeader.encode(type: type, timestamp: 0x0102030405060708, payload: Data([0xAA, 0xBB]))
            XCTAssertEqual([UInt8](data), [type.rawValue, 1, 2, 3, 4, 5, 6, 7, 8, 0xAA, 0xBB])
            let back = FrameHeader.decode(data)
            XCTAssertEqual(back?.type, type)
            XCTAssertEqual(back?.timestamp, 0x0102030405060708)
            XCTAssertEqual(back?.payload, Data([0xAA, 0xBB]))
        }
        XCTAssertEqual(FrameType.config.rawValue, 1)
        XCTAssertEqual(FrameType.key.rawValue, 2)
        XCTAssertEqual(FrameType.delta.rawValue, 3)
        XCTAssertEqual(FrameType.jpeg.rawValue, 4)
        XCTAssertNil(FrameHeader.decode(Data([1, 2, 3])))
        XCTAssertNil(FrameHeader.decode(Data(repeating: 9, count: 9)))
    }

    func testAVCDecoderConfig() {
        let sps = Data([0x67, 0x64, 0x00, 0x28, 0xAC, 0xD9])
        let pps = Data([0x68, 0xEB, 0xE3])
        let avcc = AVCDecoderConfig.build(sps: [sps], pps: [pps])
        XCTAssertEqual(avcc.map { [UInt8]($0) }, [0x01, 0x64, 0x00, 0x28, 0xFF, 0xE1, 0x00, 0x06, 0x67, 0x64, 0x00, 0x28, 0xAC, 0xD9, 0x01, 0x00, 0x03, 0x68, 0xEB, 0xE3])
        XCTAssertEqual(AVCDecoderConfig.codecString(sps: sps), "avc1.640028")
        XCTAssertNil(AVCDecoderConfig.build(sps: [], pps: [pps]))
        XCTAssertNil(AVCDecoderConfig.build(sps: [sps], pps: []))
    }

    func testStreamGeometry() {
        XCTAssertTrue(StreamGeometry.target(pixelWidth: 3024, pixelHeight: 1964) == (1920, 1246))
        XCTAssertTrue(StreamGeometry.target(pixelWidth: 1920, pixelHeight: 1080) == (1920, 1080))
        XCTAssertTrue(StreamGeometry.target(pixelWidth: 1441, pixelHeight: 901) == (1440, 900))
        XCTAssertTrue(StreamGeometry.target(pixelWidth: 5120, pixelHeight: 2880) == (1920, 1080))
        XCTAssertEqual(StreamGeometry.codecString(width: 1920, height: 1080), "avc1.640028")
        XCTAssertEqual(StreamGeometry.codecString(width: 1920, height: 1200), "avc1.640032")
    }
}

final class ViewerQueueTests: XCTestCase {
    func types(_ q: inout ViewerQueue) -> [UInt8] {
        var out: [UInt8] = []
        while let m = q.popFirst() {
            guard case .frame(let f, _) = WebSocket.decodeFrame(m, requireMask: false, maxPayload: .max) else { XCTFail(); continue }
            out.append(f.opcode == .binary ? f.payload.first! : 0)
        }
        return out
    }

    func testWaitsForKeyFrameAndSendsConfigFirst() {
        var q = ViewerQueue()
        let cfg = Data([1, 2, 3])
        XCTAssertFalse(q.offerH264(isKey: false, timestamp: 1, payload: Data([9]), config: cfg))
        XCTAssertTrue(q.isEmpty, "deltas before the first key frame are useless")
        q.offerH264(isKey: true, timestamp: 2, payload: Data([9]), config: cfg)
        q.offerH264(isKey: false, timestamp: 3, payload: Data([9]), config: cfg)
        q.offerH264(isKey: true, timestamp: 4, payload: Data([9]), config: cfg)
        XCTAssertEqual(types(&q), [1, 2, 3, 2], "config only once while unchanged")
        q.offerH264(isKey: true, timestamp: 5, payload: Data([9]), config: Data([4]))
        XCTAssertEqual(types(&q), [1, 2], "new config is sent again")
    }

    func testOverflowDropsUntilNextKeyFrame() {
        var q = ViewerQueue(maxMessages: 4)
        let cfg = Data([1])
        q.offerH264(isKey: true, timestamp: 0, payload: Data([0]), config: cfg)
        q.offerH264(isKey: false, timestamp: 1, payload: Data([0]), config: cfg)
        q.offerH264(isKey: false, timestamp: 2, payload: Data([0]), config: cfg)
        XCTAssertEqual(q.count, 4)
        XCTAssertTrue(q.offerH264(isKey: false, timestamp: 3, payload: Data([0]), config: cfg), "asks for a key frame")
        XCTAssertTrue(q.isEmpty)
        XCTAssertTrue(q.waitingForKey)
        XCTAssertFalse(q.offerH264(isKey: false, timestamp: 4, payload: Data([0]), config: cfg))
        XCTAssertTrue(q.isEmpty)
        q.offerH264(isKey: true, timestamp: 5, payload: Data([0]), config: cfg)
        XCTAssertEqual(types(&q), [1, 2], "dropped config is sent again")
    }

    func testJPEGModeKeepsOnlyNewestImages() {
        var q = ViewerQueue()
        q.setMode(.jpeg)
        q.offerH264(isKey: true, timestamp: 0, payload: Data([0]), config: Data([1]))
        XCTAssertTrue(q.isEmpty, "h264 is not sent to jpeg clients")
        for i in 0..<5 { q.offerJPEG(timestamp: UInt64(i), payload: Data([UInt8(i)])) }
        XCTAssertEqual(q.count, 2)
        q.pushControl(WebSocket.encodeText("hi"))
        XCTAssertEqual(types(&q), [0, 4, 4])
    }

    func testModeSwitchBackNeedsKeyFrameAndConfig() {
        var q = ViewerQueue()
        q.offerH264(isKey: true, timestamp: 0, payload: Data([0]), config: Data([1]))
        _ = q.popFirst(); _ = q.popFirst()
        XCTAssertFalse(q.setMode(.jpeg))
        XCTAssertTrue(q.setMode(.h264))
        XCTAssertTrue(q.waitingForKey)
        q.offerH264(isKey: true, timestamp: 1, payload: Data([0]), config: Data([1]))
        XCTAssertEqual(types(&q), [1, 2])
    }
}
