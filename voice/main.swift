import AVFoundation
import Foundation
import Speech

// The editor reads progress on stderr. Only a successful, final transcript
// goes to stdout. Never spool audio or put the transcript in an argument.
func status(_ message: String) {
    FileHandle.standardError.write(Data((message + "\n").utf8))
}

func fail(_ message: String) -> Never {
    status(message)
    exit(1)
}

// SpeechAnalyzer accepts only its negotiated format. A microphone commonly
// provides 48 kHz Float32, while the transcriber expects 16 kHz Int16.
func convert(_ buffer: AVAudioPCMBuffer, using converter: AVAudioConverter) -> AnalyzerInput? {
    guard buffer.frameLength > 0 else { return nil }
    let format = converter.outputFormat
    let frames = ceil(Double(buffer.frameLength) * format.sampleRate / buffer.format.sampleRate)
    guard let output = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: AVAudioFrameCount(frames)) else {
        fail("Cannot allocate audio buffer.")
    }
    // convert() pulls synchronously and can ask for the next chunk more
    // than once. Each tap buffer must be consumed exactly once.
    nonisolated(unsafe) var next: AVAudioPCMBuffer? = buffer
    var error: NSError?
    let result = converter.convert(to: output, error: &error) { _, state in
        state.pointee = next == nil ? .noDataNow : .haveData
        defer { next = nil }
        return next
    }
    if result == .error {
        fail(error?.localizedDescription ?? "Cannot convert microphone audio.")
    }
    return output.frameLength > 0 ? AnalyzerInput(buffer: output) : nil
}

func record(
    format: AVAudioFormat, samples: AsyncStream<AnalyzerInput>,
    input: AsyncStream<AnalyzerInput>.Continuation, analyzer: SpeechAnalyzer
) async throws -> CMTime? {
    let engine = AVAudioEngine()
    let node = engine.inputNode
    let source = node.outputFormat(forBus: 0)
    guard source.sampleRate > 0, source.channelCount > 0,
        let converter = AVAudioConverter(from: source, to: format)
    else {
        fail("Cannot use this microphone. Check Sound → Input in System Settings.")
    }
    converter.primeMethod = .none
    node.installTap(onBus: 0, bufferSize: 4096, format: source) { buffer, _ in
        guard let chunk = convert(buffer, using: converter) else { return }
        if case .dropped = input.yield(chunk) {
            fail("Speech recognition could not keep up with the microphone.")
        }
    }
    try engine.start()
    let observer = NotificationCenter.default.addObserver(
        forName: .AVAudioEngineConfigurationChange, object: engine, queue: nil
    ) { _ in fail("Microphone changed. Check the input device and try again.") }
    defer {
        NotificationCenter.default.removeObserver(observer)
        engine.stop()
        node.removeTap(onBus: 0)
    }
    status("recording")
    DispatchQueue.global().asyncAfter(deadline: .now() + 300) { input.finish() }
    return try await analyzer.analyzeSequence(samples)
}

func dictate() async throws -> String {
    let (samples, input) = AsyncStream.makeStream(of: AnalyzerInput.self, bufferingPolicy: .bufferingOldest(32))
    // An editor which disappears must never leave a microphone running.
    DispatchQueue.global().async {
        guard readLine() == "stop" else { exit(1) }
        input.finish()
    }
    let requested = CommandLine.arguments.dropFirst().first.map(Locale.init(identifier:)) ?? .current
    guard SpeechTranscriber.isAvailable,
        let locale = await SpeechTranscriber.supportedLocale(equivalentTo: requested)
    else {
        fail("Apple Speech is unavailable for \(requested.identifier) on this Mac.")
    }
    guard await AVCaptureDevice.requestAccess(for: .audio) else {
        fail("Allow microphone access in System Settings → Privacy & Security → Microphone.")
    }
    guard AVCaptureDevice.default(for: .audio) != nil else {
        fail("No microphone found. Check Sound → Input in System Settings.")
    }
    let transcriber = SpeechTranscriber(locale: locale, preset: .transcription)
    // The transcriber alone can return words even for complete silence.
    let modules: [any SpeechModule] = [transcriber, SpeechDetector()]
    if let request = try await AssetInventory.assetInstallationRequest(supporting: modules) {
        status("downloading")
        try await request.downloadAndInstall()
    }
    guard let format = await SpeechAnalyzer.bestAvailableAudioFormat(compatibleWith: modules) else {
        fail("No compatible audio format for Apple Speech.")
    }
    let analyzer = SpeechAnalyzer(modules: modules)
    try await analyzer.prepareToAnalyze(in: format)
    let transcript = Task {
        var text = ""
        for try await result in transcriber.results where result.isFinal {
            text += String(result.text.characters)
        }
        return text
    }
    let end = try await record(format: format, samples: samples, input: input, analyzer: analyzer)
    status("transcribing")
    guard let end else { fail("No audio captured. Check your microphone and try again.") }
    try await analyzer.finalizeAndFinish(through: end)
    return try await transcript.value
}

do {
    print(try await dictate())
} catch let error as SFSpeechError where error.code == .internalServiceError {
    fail("Could not recognize speech. Try again. (\(error.localizedDescription))")
} catch {
    fail(error.localizedDescription)
}
