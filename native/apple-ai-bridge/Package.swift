// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "snjo-apple-ai",
    platforms: [.macOS(.v26)],
    targets: [
        .executableTarget(name: "snjo-apple-ai", path: "Sources/snjo-apple-ai"),
    ]
)
