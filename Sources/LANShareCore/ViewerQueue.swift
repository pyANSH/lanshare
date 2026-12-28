import Foundation

/// Outgoing WebSocket messages for one viewer, bounded so a slow client can
/// never make the Mac buffer without limit.
///
/// H.264: deltas are only useful after the key frame they depend on. When the
/// queue overflows it is emptied and deltas are skipped until the next key
/// frame (the caller should then ask the encoder for one). The avcC config is
/// sent in front of a key frame whenever this client has not seen it yet.
/// JPEG: only the newest images are kept.
public struct ViewerQueue {
    public private(set) var mode: StreamMode = .h264
    public private(set) var waitingForKey = true
    public let maxMessages: Int
    public let maxBytes: Int
    private var messages: [Data] = []
    private var queuedBytes = 0
    private var sentConfig: Data?

    public init(maxMessages: Int = 60, maxBytes: Int = 8 * 1024 * 1024) {
        self.maxMessages = maxMessages
        self.maxBytes = maxBytes
    }

    public var count: Int { messages.count }
    public var isEmpty: Bool { messages.isEmpty }

    /// Switches mode. Returns true when a key frame is needed.
    @discardableResult
    public mutating func setMode(_ newMode: StreamMode) -> Bool {
        guard newMode != mode else { return false }
        mode = newMode
        dropVideo()
        waitingForKey = true
        sentConfig = nil
        return newMode == .h264
    }

    /// Control/text messages are always queued in front of pending video.
    public mutating func pushControl(_ message: Data) {
        messages.insert(message, at: 0)
        queuedBytes += message.count
    }

    /// Offers an encoded H.264 access unit. Returns true when the caller should
    /// force a key frame (this client is waiting for one or just overflowed).
    @discardableResult
    public mutating func offerH264(isKey: Bool, timestamp: UInt64, payload: Data, config: Data?) -> Bool {
        guard mode == .h264 else { return false }
        if !isKey && waitingForKey { return false }
        if isKey {
            var needed = payload.count + FrameHeader.size + 14
            if let config = config, config != sentConfig { needed += config.count + FrameHeader.size + 14 }
            if messages.count + 2 > maxMessages || queuedBytes + needed > maxBytes {
                dropVideo()
            }
            if let config = config, config != sentConfig {
                append(WebSocket.encodeFrame(opcode: .binary, payload: FrameHeader.encode(type: .config, timestamp: timestamp, payload: config)))
                sentConfig = config
            }
            guard sentConfig != nil else {
                // Cannot decode a key frame without ever having had a config.
                waitingForKey = true
                return true
            }
            append(WebSocket.encodeFrame(opcode: .binary, payload: FrameHeader.encode(type: .key, timestamp: timestamp, payload: payload)))
            waitingForKey = false
            return false
        }
        let frame = WebSocket.encodeFrame(opcode: .binary, payload: FrameHeader.encode(type: .delta, timestamp: timestamp, payload: payload))
        if messages.count + 1 > maxMessages || queuedBytes + frame.count > maxBytes {
            dropVideo()
            waitingForKey = true
            return true
        }
        append(frame)
        return false
    }

    /// Offers a JPEG image; older queued images are dropped if the client lags.
    public mutating func offerJPEG(timestamp: UInt64, payload: Data) {
        guard mode == .jpeg else { return }
        let frame = WebSocket.encodeFrame(opcode: .binary, payload: FrameHeader.encode(type: .jpeg, timestamp: timestamp, payload: payload))
        // Keep at most one waiting image besides the new one.
        while videoCount >= 2 || (queuedBytes + frame.count > maxBytes && videoCount > 0) {
            removeOldestVideo()
        }
        append(frame)
    }

    public mutating func popFirst() -> Data? {
        guard !messages.isEmpty else { return nil }
        let first = messages.removeFirst()
        queuedBytes -= first.count
        return first
    }

    private mutating func append(_ data: Data) {
        messages.append(data)
        queuedBytes += data.count
    }

    private var videoCount: Int { messages.filter(ViewerQueue.isBinary).count }

    private static func isBinary(_ message: Data) -> Bool {
        message.first.map { $0 & 0x0F == WebSocket.Opcode.binary.rawValue } ?? false
    }

    private mutating func removeOldestVideo() {
        if let index = messages.firstIndex(where: ViewerQueue.isBinary) {
            queuedBytes -= messages[index].count
            messages.remove(at: index)
        }
    }

    private mutating func dropVideo() {
        messages.removeAll(where: ViewerQueue.isBinary)
        queuedBytes = messages.reduce(0) { $0 + $1.count }
        // A dropped config may never have reached the browser: send it again
        // in front of the next key frame.
        sentConfig = nil
    }
}
