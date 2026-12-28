#if os(macOS)
import AppKit

@main
enum LANShareMain {
    @MainActor
    static func main() {
        let app = NSApplication.shared
        let delegate = AppDelegate()
        app.delegate = delegate
        // Menu bar only: no Dock icon, no main window.
        app.setActivationPolicy(.accessory)
        withExtendedLifetime(delegate) {
            app.run()
        }
    }
}
#else
@main
enum LANShareMain {
    static func main() {
        print("LANShare is a macOS app (macOS 13 or later). On this platform only LANShareCore is built and tested.")
    }
}
#endif
