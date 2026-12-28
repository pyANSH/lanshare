import Foundation

/// Binary video message sent to the browser:
/// byte 0 type, bytes 1-8 timestamp in microseconds (UInt64 big-endian), then payload.
public enum FrameType: UInt8 {
    /// H.264 decoder configuration (avcC record).
    case config = 1
    /// H.264 key frame, AVCC (4 byte length prefixed NAL units).
    case key = 2
    /// H.264 delta frame, AVCC.
    case delta = 3
    /// JPEG image.
    case jpeg = 4
}

public enum FrameHeader {
    public static let size = 9

    public static func encode(type: FrameType, timestamp: UInt64, payload: Data) -> Data {
        var out = Data(capacity: size + payload.count)
        out.append(type.rawValue)
        for i in (0..<8).reversed() { out.append(UInt8((timestamp >> (UInt64(i) * 8)) & 0xFF)) }
        out.append(payload)
        return out
    }

    public static func decode(_ data: Data) -> (type: FrameType, timestamp: UInt64, payload: Data)? {
        let b = [UInt8](data)
        guard b.count >= size, let type = FrameType(rawValue: b[0]) else { return nil }
        var ts: UInt64 = 0
        for i in 1...8 { ts = ts << 8 | UInt64(b[i]) }
        return (type, ts, Data(b[size...]))
    }
}

/// Builds the avcC record (ISO/IEC 14496-15 AVCDecoderConfigurationRecord) that
/// WebCodecs wants as `description`, from SPS and PPS NAL units without start codes.
public enum AVCDecoderConfig {
    public static func build(sps: [Data], pps: [Data], nalLengthSize: Int = 4) -> Data? {
        guard let first = sps.first, first.count >= 4, !pps.isEmpty,
              (1...4).contains(nalLengthSize), sps.count <= 31, pps.count <= 255 else { return nil }
        let s = [UInt8](first)
        var out = Data()
        out.append(1)          // configurationVersion
        out.append(s[1])       // AVCProfileIndication
        out.append(s[2])       // profile_compatibility
        out.append(s[3])       // AVCLevelIndication
        out.append(0xFC | UInt8(nalLengthSize - 1))
        out.append(0xE0 | UInt8(sps.count))
        for unit in sps {
            out.append(UInt8((unit.count >> 8) & 0xFF))
            out.append(UInt8(unit.count & 0xFF))
            out.append(unit)
        }
        out.append(UInt8(pps.count))
        for unit in pps {
            out.append(UInt8((unit.count >> 8) & 0xFF))
            out.append(UInt8(unit.count & 0xFF))
            out.append(unit)
        }
        return out
    }

    /// "avc1.PPCCLL" codec string from an SPS NAL unit.
    public static func codecString(sps: Data) -> String? {
        let s = [UInt8](sps)
        guard s.count >= 4 else { return nil }
        return String(format: "avc1.%02x%02x%02x", s[1], s[2], s[3])
    }
}

/// Output size and H.264 level for a display.
public enum StreamGeometry {
    public static let maxWidth = 1920

    /// Scales to at most `maxWidth` pixels wide, keeping the aspect ratio, with even sides.
    public static func target(pixelWidth: Int, pixelHeight: Int, maxWidth: Int = StreamGeometry.maxWidth) -> (width: Int, height: Int) {
        guard pixelWidth > 0, pixelHeight > 0 else { return (2, 2) }
        var w = pixelWidth
        var h = pixelHeight
        if w > maxWidth {
            h = Int((Double(pixelHeight) * Double(maxWidth) / Double(pixelWidth)).rounded())
            w = maxWidth
        }
        w = max(2, w & ~1)
        h = max(2, h & ~1)
        return (w, h)
    }

    /// High profile level that fits the frame size at 30 fps: 4.0 up to 8192
    /// macroblocks (1080p), 5.0 above it (e.g. 1920x1200).
    public static func h264Level(width: Int, height: Int) -> Int {
        let macroblocks = ((width + 15) / 16) * ((height + 15) / 16)
        return macroblocks <= 8192 ? 40 : 50
    }

    public static func codecString(width: Int, height: Int) -> String {
        String(format: "avc1.6400%02x", h264Level(width: width, height: height))
    }
}

/// Text messages on the WebSocket.
public enum StreamMode: String {
    case h264
    case jpeg
}

public enum ControlMessage {
    public static func hello(width: Int, height: Int, codec: String) -> String {
        let object: [String: Any] = ["type": "hello", "width": width, "height": height, "codec": codec]
        let data = (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data()
        return String(decoding: data, as: UTF8.self)
    }

    /// Parses {"type":"mode","mode":"h264"|"jpeg"}.
    public static func parseMode(_ text: String) -> StreamMode? {
        guard let data = text.data(using: .utf8),
              let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
              object["type"] as? String == "mode",
              let mode = object["mode"] as? String else { return nil }
        return StreamMode(rawValue: mode)
    }
}
