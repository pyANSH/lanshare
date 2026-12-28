#if os(macOS)
import AppKit
import CoreGraphics
import LANShareCore

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSMenuDelegate {
    static let screenRecordingSettings = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture")!

    private let passwords = PasswordManager()
    private let sessions = SessionStore()
    private let limiter = RateLimiter(maxFailures: 5, window: 300)
    private let streamer = ScreenStreamer()
    private var router: Router!
    private var server: StreamServer!
    private var statusItem: NSStatusItem!
    private let menu = NSMenu()
    private var timer: Timer?

    private var port: UInt16?
    private var serverMessage: String? = "Starting…"
    private var captureError: String?
    private var viewerCount = 0

    private lazy var expiryFormatter: DateFormatter = {
        let f = DateFormatter()
        f.dateStyle = .short
        f.timeStyle = .short
        f.doesRelativeDateFormatting = true
        return f
    }()

    func applicationDidFinishLaunching(_ notification: Notification) {
        router = Router(passwords: passwords, sessions: sessions, limiter: limiter, webRoot: AppDelegate.webRoot())
        server = StreamServer(router: router, streamer: streamer)

        // Callbacks arrive on background queues; hop to the main actor.
        let app = self
        server.onState = { state in Task { @MainActor in app.serverStateChanged(state) } }
        server.onViewers = { count in Task { @MainActor in app.viewersChanged(count) } }
        streamer.onError = { message in Task { @MainActor in app.captureErrorChanged(message) } }

        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        menu.delegate = self
        menu.autoenablesItems = false
        statusItem.menu = menu
        updateStatusButton()
        rebuildMenu()

        server.start(serviceName: "LANShare on \(LocalNetwork.computerName)")
        // Renews the password once it expires (the server then ends old sessions).
        timer = Timer.scheduledTimer(timeInterval: 30, target: self, selector: #selector(tick), userInfo: nil, repeats: true)

        if !CGPreflightScreenCaptureAccess() {
            perform(#selector(showPermissionAlert), with: nil, afterDelay: 0.5)
        }
    }

    func applicationWillTerminate(_ notification: Notification) {
        server?.stop()
    }

    // MARK: State

    private func serverStateChanged(_ state: ServerState) {
        switch state {
        case .starting:
            port = nil
            serverMessage = "Starting…"
        case .listening(let p):
            port = p
            serverMessage = nil
        case .failed(let message):
            port = nil
            serverMessage = message
        }
        updateStatusButton()
        rebuildMenu()
    }

    private func viewersChanged(_ count: Int) {
        viewerCount = count
        updateStatusButton()
        rebuildMenu()
    }

    private func captureErrorChanged(_ message: String?) {
        captureError = message
        updateStatusButton()
        rebuildMenu()
    }

    @objc private func tick() {
        _ = passwords.current
        updateStatusButton()
    }

    private var hasScreenPermission: Bool { CGPreflightScreenCaptureAccess() }

    private func updateStatusButton() {
        guard let button = statusItem?.button else { return }
        let problem = port == nil || captureError != nil || !hasScreenPermission
        let symbol = problem ? "exclamationmark.triangle" : (viewerCount > 0 ? "display.2" : "display")
        let image = NSImage(systemSymbolName: symbol, accessibilityDescription: "LANShare")
            ?? NSImage(systemSymbolName: "display", accessibilityDescription: "LANShare")
        image?.isTemplate = true
        button.image = image
        button.imagePosition = .imageLeading
        button.title = viewerCount > 0 ? " \(viewerCount)" : ""
        button.toolTip = viewerCount == 1 ? "LANShare: 1 viewer" : "LANShare: \(viewerCount) viewers"
    }

    // MARK: Menu

    func menuNeedsUpdate(_ menu: NSMenu) {
        rebuildMenu()
    }

    private var ipURL: String? {
        guard let port = port, let ip = LocalNetwork.primaryIPv4() else { return nil }
        return "http://\(ip):\(port)"
    }

    private var hostURL: String? {
        guard let port = port else { return nil }
        return "http://\(LocalNetwork.localHostName).local:\(port)"
    }

    private func rebuildMenu() {
        menu.removeAllItems()
        let current = passwords.current

        menu.addItem(header("Open on any device on this network:"))
        if let message = serverMessage {
            menu.addItem(info(message))
        } else {
            if let url = ipURL {
                menu.addItem(action(url, #selector(copyURL), monospaced: true))
            } else {
                menu.addItem(info("No network connection"))
            }
            if let url = hostURL {
                menu.addItem(action(url, #selector(copyHostURL), monospaced: true))
            }
        }
        menu.addItem(.separator())

        menu.addItem(header("Password:"))
        menu.addItem(action(current.password, #selector(copyPassword), monospaced: true))
        menu.addItem(info("Valid until \(expiryFormatter.string(from: current.expiresAt))"))
        menu.addItem(.separator())

        let copyURLItem = action("Copy URL", #selector(copyURL))
        copyURLItem.keyEquivalent = "c"
        copyURLItem.isEnabled = ipURL != nil || hostURL != nil
        menu.addItem(copyURLItem)
        let copyPasswordItem = action("Copy Password", #selector(copyPassword))
        copyPasswordItem.keyEquivalent = "p"
        menu.addItem(copyPasswordItem)
        let renewItem = action("New Password (ends all viewer sessions)", #selector(newPassword))
        renewItem.keyEquivalent = "n"
        menu.addItem(renewItem)
        menu.addItem(.separator())

        menu.addItem(info(viewerCount == 1 ? "1 viewer watching" : "\(viewerCount) viewers watching"))
        if !hasScreenPermission {
            menu.addItem(info("⚠︎ Screen Recording is not allowed"))
            menu.addItem(action("Open Screen Recording Settings…", #selector(openScreenRecordingSettings)))
            menu.addItem(action("Quit and Reopen LANShare", #selector(relaunch)))
        } else if let error = captureError {
            menu.addItem(info("⚠︎ \(error)"))
        }
        let openItem = action("Open Web Page", #selector(openWebPage))
        openItem.keyEquivalent = "o"
        openItem.isEnabled = port != nil
        menu.addItem(openItem)
        menu.addItem(.separator())
        let quitItem = action("Quit LANShare", #selector(quit))
        quitItem.keyEquivalent = "q"
        menu.addItem(quitItem)
    }

    private func header(_ title: String) -> NSMenuItem {
        let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        item.isEnabled = false
        return item
    }

    private func info(_ title: String) -> NSMenuItem {
        let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        item.isEnabled = false
        return item
    }

    private func action(_ title: String, _ selector: Selector, monospaced: Bool = false) -> NSMenuItem {
        let item = NSMenuItem(title: title, action: selector, keyEquivalent: "")
        item.target = self
        item.isEnabled = true
        if monospaced {
            item.attributedTitle = NSAttributedString(string: title, attributes: [
                .font: NSFont.monospacedSystemFont(ofSize: NSFont.systemFontSize, weight: .semibold),
            ])
            item.toolTip = "Click to copy"
        }
        return item
    }

    // MARK: Actions

    private func copy(_ text: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    @objc private func copyURL() {
        if let url = ipURL ?? hostURL { copy(url) }
    }

    @objc private func copyHostURL() {
        if let url = hostURL { copy(url) }
    }

    @objc private func copyPassword() {
        copy(passwords.current.password)
    }

    @objc private func newPassword() {
        passwords.renew()
        rebuildMenu()
    }

    @objc private func openWebPage() {
        guard let port = port, let url = URL(string: "http://localhost:\(port)") else { return }
        NSWorkspace.shared.open(url)
    }

    @objc private func openScreenRecordingSettings() {
        // Adds LANShare to the list in System Settings (and may show the system prompt).
        _ = CGRequestScreenCaptureAccess()
        NSWorkspace.shared.open(AppDelegate.screenRecordingSettings)
    }

    @objc private func relaunch() {
        let path = Bundle.main.bundlePath
        let task = Process()
        task.executableURL = URL(fileURLWithPath: "/bin/sh")
        task.arguments = ["-c", "sleep 1; /usr/bin/open \"$0\"", path]
        try? task.run()
        NSApp.terminate(nil)
    }

    @objc private func quit() {
        NSApp.terminate(nil)
    }

    @objc private func showPermissionAlert() {
        guard !CGPreflightScreenCaptureAccess() else { return }
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = "LANShare needs Screen Recording permission"
        alert.informativeText = """
        macOS only lets LANShare share your screen after you allow it.

        1. Click "Open System Settings".
        2. Under Privacy & Security > Screen Recording, turn on LANShare.
        3. Quit and reopen LANShare (from its menu bar icon) when macOS asks.

        The web page and password already work; viewers see your screen once access is allowed.
        """
        alert.addButton(withTitle: "Open System Settings")
        alert.addButton(withTitle: "Later")
        NSApp.activate(ignoringOtherApps: true)
        if alert.runModal() == .alertFirstButtonReturn {
            openScreenRecordingSettings()
        }
        updateStatusButton()
    }

    // MARK: Web files

    /// LANShare.app/Contents/Resources/web, else $LANSHARE_WEB_DIR, else ./web (development).
    static func webRoot() -> URL? {
        let fm = FileManager.default
        if let bundled = Bundle.main.resourceURL?.appendingPathComponent("web"),
           fm.fileExists(atPath: bundled.appendingPathComponent("index.html").path) {
            return bundled
        }
        if let dir = ProcessInfo.processInfo.environment["LANSHARE_WEB_DIR"], !dir.isEmpty {
            return URL(fileURLWithPath: dir, isDirectory: true)
        }
        let local = URL(fileURLWithPath: fm.currentDirectoryPath, isDirectory: true).appendingPathComponent("web")
        if fm.fileExists(atPath: local.appendingPathComponent("index.html").path) {
            return local
        }
        return nil
    }
}
#endif
