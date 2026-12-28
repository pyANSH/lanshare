// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "LANShare",
    platforms: [.macOS(.v13)],
    products: [
        .executable(name: "LANShare", targets: ["LANShare"]),
        .library(name: "LANShareCore", targets: ["LANShareCore"]),
    ],
    targets: [
        // Platform-neutral logic (Foundation only). Builds and tests on Linux too.
        .target(name: "LANShareCore"),
        .testTarget(name: "LANShareCoreTests", dependencies: ["LANShareCore"]),
        // The macOS menu bar app. On other platforms it compiles to a stub that exits.
        .executableTarget(
            name: "LANShare",
            dependencies: ["LANShareCore"],
            linkerSettings: [
                .linkedFramework("AppKit", .when(platforms: [.macOS])),
                .linkedFramework("Network", .when(platforms: [.macOS])),
                .linkedFramework("ScreenCaptureKit", .when(platforms: [.macOS])),
                .linkedFramework("VideoToolbox", .when(platforms: [.macOS])),
                .linkedFramework("CoreMedia", .when(platforms: [.macOS])),
                .linkedFramework("CoreImage", .when(platforms: [.macOS])),
                .linkedFramework("SystemConfiguration", .when(platforms: [.macOS])),
            ]
        ),
    ]
)
