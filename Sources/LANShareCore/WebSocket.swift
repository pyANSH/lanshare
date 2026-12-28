import Foundation

/// RFC 6455 helpers: handshake accept key and frame encode/decode.
public enum WebSocket {
    public static let guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
    /// Largest client frame payload we accept (clients only send small text messages).
    public static let maxClientPayload = 64 * 1024

    public enum Opcode: UInt8 {
        case continuation = 0x0
        case text = 0x1
        case binary = 0x2
        case close = 0x8
        case ping = 0x9
        case pong = 0xA
    }

    public struct Frame: Equatable {
        public var fin: Bool
        public var opcode: Opcode
        public var payload: Data

        public init(fin: Bool = true, opcode: Opcode, payload: Data) {
            self.fin = fin
            self.opcode = opcode
            self.payload = payload
        }

        /// Close code and reason of a close frame (1005 when none was given).
        public var closeCode: (code: UInt16, reason: String)? {
            guard opcode == .close else { return nil }
            let b = [UInt8](payload)
            guard b.count >= 2 else { return (1005, "") }
            let code = UInt16(b[0]) << 8 | UInt16(b[1])
            return (code, String(decoding: b[2...], as: UTF8.self))
        }
    }

    public enum DecodeResult: Equatable {
        case frame(Frame, consumed: Int)
        case incomplete
        case protocolError
    }

    /// Sec-WebSocket-Accept for a client's Sec-WebSocket-Key.
    public static func acceptKey(_ clientKey: String) -> String {
        let digest = SHA1.hash(Array((clientKey.trimmingCharacters(in: .whitespaces) + guid).utf8))
        return Data(digest).base64EncodedString()
    }

    /// Validates the upgrade request headers. Returns the client key when they are fine.
    public static func handshakeKey(_ request: HTTPRequest) -> String? {
        guard request.method == "GET",
              request.header("Upgrade")?.lowercased() == "websocket",
              let connection = request.header("Connection")?.lowercased(),
              connection.split(separator: ",").contains(where: { $0.trimmingCharacters(in: .whitespaces) == "upgrade" }),
              request.header("Sec-WebSocket-Version") == "13",
              let key = request.header("Sec-WebSocket-Key"),
              let raw = Data(base64Encoded: key), raw.count == 16
        else { return nil }
        return key
    }

    public static func handshakeResponse(key: String) -> HTTPResponse {
        HTTPResponse(status: 101, headers: [
            ("Upgrade", "websocket"),
            ("Connection", "Upgrade"),
            ("Sec-WebSocket-Accept", acceptKey(key)),
        ])
    }

    /// Encodes one frame. Server frames are unmasked; pass `mask` to build a
    /// client frame (used by tests).
    public static func encodeFrame(opcode: Opcode, payload: Data, fin: Bool = true, mask: [UInt8]? = nil) -> Data {
        var out = Data()
        out.append((fin ? 0x80 : 0) | opcode.rawValue)
        let maskBit: UInt8 = mask == nil ? 0 : 0x80
        let n = payload.count
        if n < 126 {
            out.append(maskBit | UInt8(n))
        } else if n <= 0xFFFF {
            out.append(maskBit | 126)
            out.append(UInt8(n >> 8))
            out.append(UInt8(n & 0xFF))
        } else {
            out.append(maskBit | 127)
            let len = UInt64(n)
            for i in (0..<8).reversed() { out.append(UInt8((len >> (UInt64(i) * 8)) & 0xFF)) }
        }
        if let mask = mask {
            precondition(mask.count == 4, "mask must be 4 bytes")
            out.append(contentsOf: mask)
            var i = 0
            for byte in payload {
                out.append(byte ^ mask[i & 3])
                i += 1
            }
        } else {
            out.append(payload)
        }
        return out
    }

    public static func encodeText(_ text: String) -> Data {
        encodeFrame(opcode: .text, payload: Data(text.utf8))
    }

    public static func encodeClose(code: UInt16, reason: String = "") -> Data {
        var payload = Data([UInt8(code >> 8), UInt8(code & 0xFF)])
        payload.append(Data(reason.utf8.prefix(123)))
        return encodeFrame(opcode: .close, payload: payload)
    }

    /// Decodes the first frame in `data`. With `requireMask` (the server side),
    /// unmasked frames are a protocol error as RFC 6455 demands.
    public static func decodeFrame(_ data: Data, requireMask: Bool = true, maxPayload: Int = maxClientPayload) -> DecodeResult {
        let b = [UInt8](data)
        guard b.count >= 2 else { return .incomplete }
        let fin = b[0] & 0x80 != 0
        if b[0] & 0x70 != 0 { return .protocolError } // no extensions negotiated
        guard let opcode = Opcode(rawValue: b[0] & 0x0F) else { return .protocolError }
        let masked = b[1] & 0x80 != 0
        if requireMask && !masked { return .protocolError }
        var length = UInt64(b[1] & 0x7F)
        var offset = 2
        if length == 126 {
            guard b.count >= 4 else { return .incomplete }
            length = UInt64(b[2]) << 8 | UInt64(b[3])
            offset = 4
        } else if length == 127 {
            guard b.count >= 10 else { return .incomplete }
            length = 0
            for i in 0..<8 { length = length << 8 | UInt64(b[2 + i]) }
            offset = 10
        }
        let isControl = opcode.rawValue & 0x8 != 0
        if isControl && (length > 125 || !fin) { return .protocolError }
        if length > UInt64(maxPayload) { return .protocolError }
        var mask: [UInt8] = []
        if masked {
            guard b.count >= offset + 4 else { return .incomplete }
            mask = Array(b[offset..<(offset + 4)])
            offset += 4
        }
        let n = Int(length)
        guard b.count >= offset + n else { return .incomplete }
        var payload = [UInt8](b[offset..<(offset + n)])
        if masked {
            for i in 0..<n { payload[i] ^= mask[i & 3] }
        }
        return .frame(Frame(fin: fin, opcode: opcode, payload: Data(payload)), consumed: offset + n)
    }
}
