// Read fixture window metadata or inspect an in-memory frame from the test harness.
import CoreGraphics
import Foundation
import ImageIO

@main struct BackgroundRenderProbe {
    static func main() throws {
        let args = CommandLine.arguments
        if args.count == 3, args[1] == "windows", let pid = Int(args[2]), pid > 0 {
            // The on-screen list is ordered front to back. Only publish this fixture's geometry.
            let list = CGWindowListCopyWindowInfo(.optionOnScreenOnly, kCGNullWindowID) as? [[String:Any]] ?? []
            let windows = list.compactMap { row -> [String:Any]? in
                guard row[kCGWindowOwnerPID as String] as? Int == pid,
                      let id = row[kCGWindowNumber as String] as? Int,
                      let alpha = row[kCGWindowAlpha as String] as? Double,
                      let bounds = row[kCGWindowBounds as String] as? [String:Any],
                      let rect = CGRect(dictionaryRepresentation: bounds as CFDictionary) else { return nil }
                return ["id": id, "alpha": alpha, "bounds": [rect.minX, rect.minY, rect.maxX, rect.maxY]]
            }
            FileHandle.standardOutput.write(try JSONSerialization.data(withJSONObject: windows))
            return
        }
        guard args.count == 6, args[1] == "marker",
              let width = Int(args[2]), let height = Int(args[3]),
              let pointsWide = Int(args[4]), let pointsHigh = Int(args[5]),
              pointsWide >= 36, pointsHigh >= 108, width > 0, width <= 1280, height > 0, height <= 8192 else { exit(2) }
        let data = FileHandle.standardInput.readDataToEndOfFile()
        guard let source = CGImageSourceCreateWithData(data as CFData, nil),
              let image = CGImageSourceCreateImageAtIndex(source, 0, nil),
              image.width == width, image.height == height else { exit(3) }
        let sx = CGFloat(width) / CGFloat(pointsWide), sy = CGFloat(height) / CGFloat(pointsHigh)
        // Sample the central 8x8 logical points of each 24x24 square. The bottom
        // right origin is shared across title-bar styles and window scale factors.
        func sample(_ y: CGFloat) -> [UInt8] {
            let rect = CGRect(x: CGFloat(width) - 28*sx, y: CGFloat(height) - (y+4)*sy, width: 8*sx, height: 8*sy)
            guard let patch = image.cropping(to: rect),
                  let ctx = CGContext(data: nil, width: 1, height: 1, bitsPerComponent: 8, bytesPerRow: 4,
                                      space: CGColorSpace(name: CGColorSpace.sRGB)!,
                                      bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue),
                  let pixels = ctx.data else { exit(4) }
            ctx.interpolationQuality = .high
            ctx.draw(patch, in: CGRect(x: 0, y: 0, width: 1, height: 1))
            return withExtendedLifetime(ctx) {
                Array(UnsafeBufferPointer(start: pixels.assumingMemoryBound(to: UInt8.self), count: 4))
            }
        }
        let pair = sample(56) + sample(96)
        let cyan: [UInt8] = [0, 255, 255, 255], magenta: [UInt8] = [255, 0, 255, 255]
        // Allow for display color conversion. Never return captured pixels to logs.
        func matches(_ expected: [UInt8]) -> Bool {
            zip(pair, expected).allSatisfy { abs(Int($0) - Int($1)) <= 48 }
        }
        print(matches(cyan + magenta) ? 0 : matches(magenta + cyan) ? 1 : -1)
    }
}
