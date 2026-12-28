#if os(macOS)
import Foundation
import CoreGraphics
import CoreMedia
import CoreVideo
import CoreImage
import ImageIO
import QuartzCore
import ScreenCaptureKit
import VideoToolbox
import LANShareCore

enum StreamOutput {
    /// H.264 access unit in AVCC form; `config` is the current avcC record.
    case h264(isKey: Bool, timestamp: UInt64, payload: Data, config: Data?)
    case jpeg(timestamp: UInt64, payload: Data)
}

/// Captures the main display with ScreenCaptureKit and encodes it.
///
/// Runs only while someone watches (`setDemand`). H.264 (VideoToolbox, real time,
/// key frame at least every 2 s and on request) for WebCodecs viewers; JPEG at up
/// to 10 fps only while a JPEG viewer is connected. All state is on `captureQueue`
/// except the avcC record, which the encoder's output thread updates under a lock.
final class ScreenStreamer: NSObject, SCStreamOutput, SCStreamDelegate {
    static let frameRate: Int32 = 30
    static let jpegInterval: Double = 0.1
    static let jpegQuality: Double = 0.6
    /// When the screen does not change, ScreenCaptureKit sends no frames. Re-send the
    /// last one after this long so new viewers get a picture and key frames go out.
    static let idleRepeat: Double = 1.0

    /// Called on encoder/capture threads.
    var onOutput: ((StreamOutput) -> Void)?
    /// nil when capture works again. Called on the capture queue.
    var onError: ((String?) -> Void)?

    private let captureQueue = DispatchQueue(label: "dev.lanshare.capture", qos: .userInteractive)
    private var wantH264 = false
    private var wantJPEG = false
    private var forceKeyFrame = false
    private var activeStream: SCStream?
    private var starting = false
    private var encoder: VTCompressionSession?
    private var encoderWidth = 0
    private var encoderHeight = 0
    private let configLock = NSLock()
    private var currentConfig: Data?
    private var lastJPEG: Double = 0
    private var lastPixelBuffer: CVPixelBuffer?
    private var lastFrameAt: Double = 0
    private var idleTimer: DispatchSourceTimer?
    private lazy var ciContext = CIContext()

    /// Size of the video: main display in native pixels, at most 1920 wide.
    static var outputSize: (width: Int, height: Int) {
        let display = CGMainDisplayID()
        if let mode = CGDisplayCopyDisplayMode(display) {
            return StreamGeometry.target(pixelWidth: mode.pixelWidth, pixelHeight: mode.pixelHeight)
        }
        return StreamGeometry.target(pixelWidth: Int(CGDisplayPixelsWide(display)), pixelHeight: Int(CGDisplayPixelsHigh(display)))
    }

    /// Which outputs viewers need. Starts capture for any viewer, stops it for none.
    func setDemand(h264: Bool, jpeg: Bool) {
        captureQueue.async {
            let hadH264 = self.wantH264
            self.wantH264 = h264
            self.wantJPEG = jpeg
            if hadH264 && !h264 { self.teardownEncoder() }
            if h264 || jpeg {
                if self.activeStream == nil && !self.starting { self.startCapture() }
            } else if !self.starting {
                self.stopCapture()
            }
        }
    }

    func requestKeyFrame() {
        captureQueue.async { self.forceKeyFrame = true }
    }

    // MARK: Capture

    private func startCapture() {
        starting = true
        SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { [weak self] content, error in
            guard let self = self else { return }
            self.captureQueue.async { self.contentLoaded(content, error: error) }
        }
    }

    private func contentLoaded(_ content: SCShareableContent?, error: Error?) {
        guard wantH264 || wantJPEG else {
            starting = false
            return
        }
        let mainID = CGMainDisplayID()
        guard let content = content,
              let display = content.displays.first(where: { $0.displayID == mainID }) ?? content.displays.first else {
            starting = false
            onError?(ScreenStreamer.describe(error) ?? "No display to capture.")
            return
        }
        let size = ScreenStreamer.outputSize
        let configuration = SCStreamConfiguration()
        configuration.width = size.width
        configuration.height = size.height
        configuration.minimumFrameInterval = CMTime(value: 1, timescale: ScreenStreamer.frameRate)
        configuration.pixelFormat = kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
        configuration.showsCursor = true
        configuration.queueDepth = 5
        // The whole display, every window.
        let filter = SCContentFilter(display: display, excludingWindows: [])
        let newStream = SCStream(filter: filter, configuration: configuration, delegate: self)
        do {
            try newStream.addStreamOutput(self, type: .screen, sampleHandlerQueue: captureQueue)
        } catch {
            starting = false
            onError?(ScreenStreamer.describe(error))
            return
        }
        activeStream = newStream
        newStream.startCapture { [weak self] error in
            guard let self = self else { return }
            self.captureQueue.async {
                self.starting = false
                if let error = error {
                    if self.activeStream === newStream { self.activeStream = nil }
                    self.onError?(ScreenStreamer.describe(error))
                    return
                }
                self.onError?(nil)
                self.startIdleTimer()
                if !(self.wantH264 || self.wantJPEG) { self.stopCapture() }
            }
        }
    }

    private func stopCapture() {
        idleTimer?.cancel()
        idleTimer = nil
        lastPixelBuffer = nil
        teardownEncoder()
        guard let current = activeStream else { return }
        activeStream = nil
        current.stopCapture { _ in }
    }

    private func startIdleTimer() {
        idleTimer?.cancel()
        let timer = DispatchSource.makeTimerSource(queue: captureQueue)
        timer.schedule(deadline: .now() + 0.25, repeating: 0.25)
        timer.setEventHandler { [weak self] in self?.repeatIfIdle() }
        timer.resume()
        idleTimer = timer
    }

    private func repeatIfIdle() {
        guard activeStream != nil, let pixelBuffer = lastPixelBuffer else { return }
        let now = CACurrentMediaTime()
        let idle = now - lastFrameAt
        if idle >= ScreenStreamer.idleRepeat || (forceKeyFrame && wantH264 && idle >= 0.2) {
            process(pixelBuffer, time: CMClockGetTime(CMClockGetHostTimeClock()))
        }
    }

    static func describe(_ error: Error?) -> String? {
        guard let error = error else { return nil }
        if let scError = error as? SCStreamError, scError.code == .userDeclined {
            return "Screen Recording permission is missing."
        }
        return "Screen capture failed: \(error.localizedDescription)"
    }

    // SCStreamDelegate
    func stream(_ stream: SCStream, didStopWithError error: Error) {
        captureQueue.async {
            guard self.activeStream === stream else { return }
            self.activeStream = nil
            self.idleTimer?.cancel()
            self.idleTimer = nil
            self.lastPixelBuffer = nil
            self.teardownEncoder()
            self.onError?(ScreenStreamer.describe(error))
            // Display changes and similar stop the stream; start again if still needed.
            self.captureQueue.asyncAfter(deadline: .now() + 2) {
                if (self.wantH264 || self.wantJPEG) && self.activeStream == nil && !self.starting { self.startCapture() }
            }
        }
    }

    // SCStreamOutput, called on captureQueue.
    func stream(_ stream: SCStream, didOutputSampleBuffer sampleBuffer: CMSampleBuffer, of type: SCStreamOutputType) {
        guard type == .screen, sampleBuffer.isValid,
              let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[SCStreamFrameInfo: Any]],
              let statusRaw = attachments.first?[.status] as? Int,
              let status = SCFrameStatus(rawValue: statusRaw), status == .complete,
              let pixelBuffer = CMSampleBufferGetImageBuffer(sampleBuffer) else { return }
        lastPixelBuffer = pixelBuffer
        process(pixelBuffer, time: CMSampleBufferGetPresentationTimeStamp(sampleBuffer))
    }

    private func process(_ pixelBuffer: CVPixelBuffer, time: CMTime) {
        let now = CACurrentMediaTime()
        lastFrameAt = now
        let seconds = CMTimeGetSeconds(time)
        let micros: UInt64 = seconds.isFinite && seconds > 0 ? UInt64(seconds * 1_000_000) : UInt64(now * 1_000_000)
        if wantH264 { encode(pixelBuffer, time: time, micros: micros) }
        if wantJPEG && now - lastJPEG >= ScreenStreamer.jpegInterval {
            lastJPEG = now
            sendJPEG(pixelBuffer, micros: micros)
        }
    }

    // MARK: H.264

    private func encode(_ pixelBuffer: CVPixelBuffer, time: CMTime, micros: UInt64) {
        let width = CVPixelBufferGetWidth(pixelBuffer)
        let height = CVPixelBufferGetHeight(pixelBuffer)
        if encoder == nil || width != encoderWidth || height != encoderHeight {
            teardownEncoder()
            encoder = ScreenStreamer.makeEncoder(width: width, height: height)
            encoderWidth = width
            encoderHeight = height
            forceKeyFrame = true
        }
        guard let session = encoder else { return }
        var properties: CFDictionary?
        if forceKeyFrame {
            forceKeyFrame = false
            properties = [kVTEncodeFrameOptionKey_ForceKeyFrame as String: true] as CFDictionary
        }
        let status = VTCompressionSessionEncodeFrame(session, imageBuffer: pixelBuffer, presentationTimeStamp: time,
                                                     duration: .invalid, frameProperties: properties, infoFlagsOut: nil) { [weak self] status, _, sample in
            guard status == noErr, let sample = sample else { return }
            self?.encoded(sample, micros: micros)
        }
        if status != noErr {
            // Recreated on the next frame.
            teardownEncoder()
        }
    }

    static func makeEncoder(width: Int, height: Int) -> VTCompressionSession? {
        var created: VTCompressionSession?
        let status = VTCompressionSessionCreate(allocator: kCFAllocatorDefault, width: Int32(width), height: Int32(height),
                                                codecType: kCMVideoCodecType_H264, encoderSpecification: nil,
                                                imageBufferAttributes: nil, compressedDataAllocator: nil,
                                                outputCallback: nil, refcon: nil, compressionSessionOut: &created)
        guard status == noErr, let session = created else { return nil }
        let level = StreamGeometry.h264Level(width: width, height: height) <= 40
            ? kVTProfileLevel_H264_High_4_0 : kVTProfileLevel_H264_High_5_0
        let bitRate = max(2_000_000, width * height * 4)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_RealTime, value: kCFBooleanTrue)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: level)
        // No B-frames: every frame can be shown as soon as it arrives.
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: Int(ScreenStreamer.frameRate) * 2))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration, value: NSNumber(value: 2.0))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: Int(ScreenStreamer.frameRate)))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AverageBitRate, value: NSNumber(value: bitRate))
        VTCompressionSessionPrepareToEncodeFrames(session)
        return session
    }

    private func teardownEncoder() {
        if let session = encoder {
            VTCompressionSessionCompleteFrames(session, untilPresentationTimeStamp: .invalid)
            VTCompressionSessionInvalidate(session)
        }
        encoder = nil
        encoderWidth = 0
        encoderHeight = 0
        configLock.lock()
        currentConfig = nil
        configLock.unlock()
    }

    /// VideoToolbox output thread.
    private func encoded(_ sample: CMSampleBuffer, micros: UInt64) {
        var isKey = true
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: false) as? [[String: Any]],
           let notSync = attachments.first?[kCMSampleAttachmentKey_NotSync as String] as? Bool {
            isKey = !notSync
        }
        var config: Data?
        configLock.lock()
        if isKey, let format = CMSampleBufferGetFormatDescription(sample), let record = ScreenStreamer.avcC(from: format) {
            currentConfig = record
        }
        config = currentConfig
        configLock.unlock()

        guard let block = CMSampleBufferGetDataBuffer(sample) else { return }
        let length = CMBlockBufferGetDataLength(block)
        guard length > 0 else { return }
        var payload = Data(count: length)
        let copied = payload.withUnsafeMutableBytes { raw -> OSStatus in
            guard let base = raw.baseAddress else { return -1 }
            return CMBlockBufferCopyDataBytes(block, atOffset: 0, dataLength: length, destination: base)
        }
        guard copied == kCMBlockBufferNoErr else { return }
        onOutput?(.h264(isKey: isKey, timestamp: micros, payload: payload, config: config))
    }

    /// avcC record from the encoder's SPS/PPS.
    static func avcC(from format: CMFormatDescription) -> Data? {
        var count = 0
        var nalHeaderLength: Int32 = 0
        guard CMVideoFormatDescriptionGetH264ParameterSetAtIndex(format, parameterSetIndex: 0, parameterSetPointerOut: nil,
                                                                 parameterSetSizeOut: nil, parameterSetCountOut: &count,
                                                                 nalUnitHeaderLengthOut: &nalHeaderLength) == noErr else { return nil }
        var sps: [Data] = []
        var pps: [Data] = []
        for index in 0..<count {
            var pointer: UnsafePointer<UInt8>?
            var size = 0
            guard CMVideoFormatDescriptionGetH264ParameterSetAtIndex(format, parameterSetIndex: index, parameterSetPointerOut: &pointer,
                                                                     parameterSetSizeOut: &size, parameterSetCountOut: nil,
                                                                     nalUnitHeaderLengthOut: nil) == noErr,
                  let bytes = pointer, size > 0 else { continue }
            let unit = Data(bytes: bytes, count: size)
            switch bytes[0] & 0x1F {
            case 7: sps.append(unit)
            case 8: pps.append(unit)
            default: break
            }
        }
        return AVCDecoderConfig.build(sps: sps, pps: pps, nalLengthSize: Int(nalHeaderLength))
    }

    // MARK: JPEG

    private func sendJPEG(_ pixelBuffer: CVPixelBuffer, micros: UInt64) {
        let image = CIImage(cvPixelBuffer: pixelBuffer)
        guard let space = CGColorSpace(name: CGColorSpace.sRGB) else { return }
        let options: [CIImageRepresentationOption: Any] = [
            CIImageRepresentationOption(rawValue: kCGImageDestinationLossyCompressionQuality as String): ScreenStreamer.jpegQuality,
        ]
        guard let data = ciContext.jpegRepresentation(of: image, colorSpace: space, options: options) else { return }
        onOutput?(.jpeg(timestamp: micros, payload: data))
    }
}
#endif
