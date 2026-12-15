// 职责: 用 macOS CoreImage 的 CIDetector 解码 PNG 里的 QR 码，供 verify.mjs 比对原文。
// 关联文件:
//   frontend/scripts/verify-qrcode/verify.mjs
//   frontend/src/lib/qrcode.ts
// 用法:
//   swift scripts/verify-qrcode/decode.swift a.png b.png ...
//   向 stdout 输出 JSON 数组：[{"file": "a.png", "messages": ["..."]}, ...]；读不了的文件带 "error"。
import CoreImage
import Foundation

guard let detector = CIDetector(
  ofType: CIDetectorTypeQRCode,
  context: nil,
  options: [CIDetectorAccuracy: CIDetectorAccuracyHigh]
) else {
  FileHandle.standardError.write("CIDetector for QR codes is unavailable\n".data(using: .utf8)!)
  exit(2)
}

var results: [[String: Any]] = []
for path in CommandLine.arguments.dropFirst() {
  guard let image = CIImage(contentsOf: URL(fileURLWithPath: path)) else {
    results.append(["file": path, "error": "unreadable image"])
    continue
  }
  let messages = detector.features(in: image).compactMap { ($0 as? CIQRCodeFeature)?.messageString }
  results.append(["file": path, "messages": messages])
}
let json = try JSONSerialization.data(withJSONObject: results, options: [])
FileHandle.standardOutput.write(json)
