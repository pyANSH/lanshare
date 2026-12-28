#if os(macOS)
import Foundation
import Network
import LANShareCore

enum ServerState: Sendable {
    case starting
    case listening(port: UInt16)
    case failed(String)
}

/// One browser that is watching over a WebSocket.
private final class Viewer {
    let id: ObjectIdentifier
    let connection: NWConnection
    let token: String
    var queue = ViewerQueue()
    var inbox = Data()
    var sending = false
    var sendStarted = Date()
    var closed = false

    init(connection: NWConnection, token: String) {
        self.id = ObjectIdentifier(connection)
        self.connection = connection
        self.token = token
    }
}

/// Small HTTP + WebSocket server on the LAN (Network.framework, no dependencies).
/// All state lives on `queue`. Requests go through LANShareCore's Router.
final class StreamServer {
    static let firstPort: UInt16 = 8080
    static let lastPort: UInt16 = 8090
    static let maxConnections = 64
    static let maxViewers = 16
    /// A viewer whose socket has not taken a frame for this long is dropped.
    static let stalledAfter: TimeInterval = 20
    static let requestTimeout: TimeInterval = 10

    let router: Router
    let streamer: ScreenStreamer

    /// Called on the server queue.
    var onState: ((ServerState) -> Void)?
    var onViewers: ((Int) -> Void)?

    private let queue = DispatchQueue(label: "dev.lanshare.server")
    private var listener: NWListener?
    private var listenerReady = false
    private var serviceName = "LANShare"
    private var pending: [ObjectIdentifier: NWConnection] = [:]
    private var viewers: [ObjectIdentifier: Viewer] = [:]
    private var housekeeping: DispatchSourceTimer?

    init(router: Router, streamer: ScreenStreamer) {
        self.router = router
        self.streamer = streamer
        router.passwords.addObserver { [weak self] _ in
            // New password: every viewer of the old one must go (close code 4001).
            guard let self = self else { return }
            self.queue.async { self.checkViewers() }
        }
        streamer.onOutput = { [weak self] output in
            guard let self = self else { return }
            self.queue.async { self.deliver(output) }
        }
    }

    func start(serviceName: String) {
        queue.async {
            self.serviceName = serviceName
            self.report(.starting)
            self.listen(on: StreamServer.firstPort)
            let timer = DispatchSource.makeTimerSource(queue: self.queue)
            timer.schedule(deadline: .now() + 2, repeating: 2)
            timer.setEventHandler { [weak self] in self?.checkViewers() }
            timer.resume()
            self.housekeeping = timer
        }
    }

    func stop() {
        queue.sync {
            housekeeping?.cancel()
            housekeeping = nil
            listener?.cancel()
            listener = nil
            for v in viewers.values { close(v, code: 1001, reason: "server_stopped") }
            for c in pending.values { c.cancel() }
            pending.removeAll()
            streamer.setDemand(h264: false, jpeg: false)
        }
    }

    // MARK: Listening

    private func listen(on port: UInt16) {
        guard port <= StreamServer.lastPort else {
            report(.failed("Ports \(StreamServer.firstPort)-\(StreamServer.lastPort) are all in use."))
            return
        }
        guard let nwPort = NWEndpoint.Port(rawValue: port),
              let listener = try? NWListener(using: .tcp, on: nwPort) else {
            listen(on: port + 1)
            return
        }
        listener.service = NWListener.Service(name: serviceName, type: "_http._tcp")
        listener.stateUpdateHandler = { [weak self, weak listener] state in
            guard let self = self, let listener = listener, self.listener === listener else { return }
            switch state {
            case .ready:
                self.listenerReady = true
                self.report(.listening(port: port))
            case .failed(let error):
                listener.cancel()
                self.listener = nil
                if self.listenerReady {
                    // Was working (e.g. the network changed): try the same port again.
                    self.listenerReady = false
                    self.report(.failed("Server stopped (\(error.localizedDescription)), restarting…"))
                    self.queue.asyncAfter(deadline: .now() + 2) { self.listen(on: port) }
                } else {
                    self.listen(on: port + 1)
                }
            case .waiting(let error):
                if case .posix(let code) = error, code == .EADDRINUSE {
                    listener.cancel()
                    self.listener = nil
                    self.listen(on: port + 1)
                }
            default:
                break
            }
        }
        listener.newConnectionHandler = { [weak self] connection in
            self?.accept(connection)
        }
        self.listener = listener
        listener.start(queue: queue)
    }

    private func report(_ state: ServerState) {
        onState?(state)
    }

    // MARK: HTTP

    private func accept(_ connection: NWConnection) {
        guard pending.count + viewers.count < StreamServer.maxConnections else {
            connection.cancel()
            return
        }
        let id = ObjectIdentifier(connection)
        pending[id] = connection
        connection.stateUpdateHandler = { [weak self] state in
            switch state {
            case .failed, .cancelled:
                self?.connectionEnded(id)
            default:
                break
            }
        }
        connection.start(queue: queue)
        queue.asyncAfter(deadline: .now() + StreamServer.requestTimeout) { [weak self, weak connection] in
            // Still no complete request: slow or idle client.
            if let self = self, let connection = connection, self.pending[id] === connection {
                connection.cancel()
            }
        }
        readRequest(connection, buffer: Data())
    }

    private func connectionEnded(_ id: ObjectIdentifier) {
        pending[id] = nil
        if let viewer = viewers.removeValue(forKey: id) {
            viewer.closed = true
            viewersChanged()
        }
    }

    private func readRequest(_ connection: NWConnection, buffer: Data) {
        connection.receive(minimumIncompleteLength: 1, maximumLength: 16 * 1024) { [weak self] data, _, isComplete, error in
            guard let self = self else { return }
            var buffer = buffer
            if let data = data { buffer.append(data) }
            switch HTTPParser.parse(buffer) {
            case .incomplete:
                if isComplete || error != nil {
                    connection.cancel()
                } else {
                    self.readRequest(connection, buffer: buffer)
                }
            case .invalid(let status):
                self.respond(connection, .text(status, HTTPResponse.reason(status)), includeBody: true)
            case .complete(let request, let consumed):
                let ip = StreamServer.clientIP(connection)
                switch self.router.handle(request, clientIP: ip) {
                case .response(let response):
                    self.respond(connection, response, includeBody: request.method != "HEAD")
                case .upgradeWebSocket(let token, let response):
                    let leftover = Data(buffer.dropFirst(consumed))
                    self.upgrade(connection, token: token, response: response, leftover: leftover)
                }
            }
        }
    }

    private func respond(_ connection: NWConnection, _ response: HTTPResponse, includeBody: Bool) {
        pending[ObjectIdentifier(connection)] = nil
        connection.send(content: response.serialize(includeBody: includeBody), contentContext: .finalMessage, isComplete: true,
                        completion: .contentProcessed { _ in connection.cancel() })
    }

    static func clientIP(_ connection: NWConnection) -> String {
        if case .hostPort(let host, _) = connection.endpoint {
            switch host {
            case .ipv4(let address): return "\(address)"
            case .ipv6(let address): return "\(address)"
            case .name(let name, _): return name
            @unknown default: return "\(host)"
            }
        }
        return "\(connection.endpoint)"
    }

    // MARK: WebSocket viewers

    private func upgrade(_ connection: NWConnection, token: String, response: HTTPResponse, leftover: Data) {
        let id = ObjectIdentifier(connection)
        pending[id] = nil
        guard viewers.count < StreamServer.maxViewers else {
            respond(connection, .json(503, ["error": "too_many_viewers"]), includeBody: true)
            return
        }
        let viewer = Viewer(connection: connection, token: token)
        viewers[id] = viewer
        connection.send(content: response.serialize(), completion: .contentProcessed { _ in })
        let size = ScreenStreamer.outputSize
        let hello = ControlMessage.hello(width: size.width, height: size.height,
                                         codec: StreamGeometry.codecString(width: size.width, height: size.height))
        viewer.queue.pushControl(WebSocket.encodeText(hello))
        pump(viewer)
        viewer.inbox = leftover
        processInbox(viewer)
        receive(viewer)
        viewersChanged()
        streamer.requestKeyFrame()
    }

    private func receive(_ viewer: Viewer) {
        viewer.connection.receive(minimumIncompleteLength: 1, maximumLength: 64 * 1024) { [weak self, weak viewer] data, _, isComplete, error in
            guard let self = self, let viewer = viewer, !viewer.closed else { return }
            if let data = data { viewer.inbox.append(data) }
            self.processInbox(viewer)
            if viewer.closed { return }
            if isComplete || error != nil {
                self.drop(viewer)
            } else {
                self.receive(viewer)
            }
        }
    }

    private func processInbox(_ viewer: Viewer) {
        while !viewer.closed {
            switch WebSocket.decodeFrame(viewer.inbox) {
            case .incomplete:
                return
            case .protocolError:
                close(viewer, code: 1002, reason: "protocol_error")
                return
            case .frame(let frame, let consumed):
                viewer.inbox = Data(viewer.inbox.dropFirst(consumed))
                handle(frame, from: viewer)
            }
        }
    }

    private func handle(_ frame: WebSocket.Frame, from viewer: Viewer) {
        switch frame.opcode {
        case .text:
            if let mode = ControlMessage.parseMode(String(decoding: frame.payload, as: UTF8.self)) {
                if viewer.queue.setMode(mode) { streamer.requestKeyFrame() }
                updateDemand()
            }
        case .ping:
            viewer.queue.pushControl(WebSocket.encodeFrame(opcode: .pong, payload: frame.payload))
            pump(viewer)
        case .close:
            close(viewer, code: 1000, reason: "")
        case .binary, .continuation, .pong:
            break
        }
    }

    private func pump(_ viewer: Viewer) {
        guard !viewer.sending, !viewer.closed, let message = viewer.queue.popFirst() else { return }
        viewer.sending = true
        viewer.sendStarted = Date()
        viewer.connection.send(content: message, completion: .contentProcessed { [weak self, weak viewer] error in
            guard let self = self, let viewer = viewer else { return }
            viewer.sending = false
            if error != nil {
                self.drop(viewer)
            } else {
                self.pump(viewer)
            }
        })
    }

    /// Sends a close frame, then ends the connection.
    private func close(_ viewer: Viewer, code: UInt16, reason: String) {
        guard !viewer.closed else { return }
        viewer.closed = true
        let connection = viewer.connection
        connection.send(content: WebSocket.encodeClose(code: code, reason: reason), contentContext: .finalMessage, isComplete: true,
                        completion: .contentProcessed { _ in connection.cancel() })
        // Do not wait forever for a client that stopped reading.
        queue.asyncAfter(deadline: .now() + 3) { connection.forceCancel() }
        remove(viewer)
    }

    private func drop(_ viewer: Viewer) {
        viewer.closed = true
        viewer.connection.cancel()
        remove(viewer)
    }

    private func remove(_ viewer: Viewer) {
        if viewers.removeValue(forKey: viewer.id) != nil {
            viewersChanged()
        }
    }

    private func viewersChanged() {
        updateDemand()
        onViewers?(viewers.count)
    }

    private func updateDemand() {
        let open = viewers.values.filter { !$0.closed }
        streamer.setDemand(h264: open.contains { $0.queue.mode == .h264 },
                           jpeg: open.contains { $0.queue.mode == .jpeg })
    }

    /// Ends viewers whose session is gone (new password, log out) and stalled ones.
    private func checkViewers() {
        let now = Date()
        var needKey = false
        for viewer in Array(viewers.values) {
            if !router.isSessionValid(viewer.token) {
                close(viewer, code: 4001, reason: "session_ended")
            } else if viewer.sending && now.timeIntervalSince(viewer.sendStarted) > StreamServer.stalledAfter {
                drop(viewer)
            } else if viewer.queue.mode == .h264 && viewer.queue.waitingForKey {
                needKey = true
            }
        }
        if needKey { streamer.requestKeyFrame() }
    }

    private func deliver(_ output: StreamOutput) {
        var needKey = false
        for viewer in viewers.values where !viewer.closed {
            switch output {
            case .h264(let isKey, let timestamp, let payload, let config):
                if viewer.queue.offerH264(isKey: isKey, timestamp: timestamp, payload: payload, config: config) {
                    needKey = true
                }
            case .jpeg(let timestamp, let payload):
                viewer.queue.offerJPEG(timestamp: timestamp, payload: payload)
            }
            pump(viewer)
        }
        if needKey { streamer.requestKeyFrame() }
    }
}
#endif
