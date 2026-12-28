#if os(macOS)
import Foundation
import SystemConfiguration

/// The Mac's addresses as other devices on the LAN see them.
enum LocalNetwork {
    /// Best IPv4 address for the URL: Wi-Fi/Ethernet (en*) first, then anything
    /// else that is up, never loopback, link-local or VPN tunnels.
    static func primaryIPv4() -> String? {
        allIPv4().first?.address
    }

    static func allIPv4() -> [(interface: String, address: String)] {
        var head: UnsafeMutablePointer<ifaddrs>?
        guard getifaddrs(&head) == 0, let first = head else { return [] }
        defer { freeifaddrs(head) }
        var result: [(interface: String, address: String)] = []
        for ptr in sequence(first: first, next: { $0.pointee.ifa_next }) {
            let entry = ptr.pointee
            let flags = Int32(bitPattern: entry.ifa_flags)
            guard let addr = entry.ifa_addr,
                  addr.pointee.sa_family == sa_family_t(AF_INET),
                  flags & IFF_UP != 0, flags & IFF_RUNNING != 0, flags & IFF_LOOPBACK == 0 else { continue }
            let name = String(cString: entry.ifa_name)
            if name.hasPrefix("utun") || name.hasPrefix("awdl") || name.hasPrefix("llw") || name.hasPrefix("ipsec") { continue }
            var host = [CChar](repeating: 0, count: Int(NI_MAXHOST))
            guard getnameinfo(addr, socklen_t(addr.pointee.sa_len), &host, socklen_t(host.count), nil, 0, NI_NUMERICHOST) == 0 else { continue }
            let address = String(cString: host)
            if address.hasPrefix("169.254.") { continue }
            result.append((name, address))
        }
        func rank(_ name: String) -> Int {
            if name == "en0" { return 0 }
            if name.hasPrefix("en") { return 1 }
            if name.hasPrefix("bridge") { return 3 }
            return 2
        }
        return result.sorted { (rank($0.interface), $0.interface) < (rank($1.interface), $1.interface) }
    }

    /// Bonjour host name without ".local", e.g. "Annas-MacBook-Air".
    static var localHostName: String {
        if let name = SCDynamicStoreCopyLocalHostName(nil) as String?, !name.isEmpty {
            return name
        }
        var name = ProcessInfo.processInfo.hostName
        if name.hasSuffix(".local") { name = String(name.dropLast(6)) }
        return name
    }

    /// Human friendly computer name for the Bonjour service, e.g. "Anna's MacBook Air".
    static var computerName: String {
        if let name = SCDynamicStoreCopyComputerName(nil, nil) as String?, !name.isEmpty {
            return name
        }
        return localHostName
    }
}
#endif
