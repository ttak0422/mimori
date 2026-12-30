// Dedicated, non-persistent viewer. Receives only an inline document over
// stdin. There is no URL option, editor bridge, script message handler or CLI
// credential environment. Runtime validation also runs before this boundary.
import AppKit
import WebKit

struct Document: Decodable {
    let title: String
    let html: String
}

struct Result: Encodable {
    let height: Int
    let png: Data
}

@MainActor
final class Viewer: NSObject, WKNavigationDelegate, NSWindowDelegate {
    private var window: NSWindow?
    private var browser: WKWebView?
    private var loaded = false
    private var settled = false
    private let visible: Bool
    private let document: Document

    init(_ doc: Document, _ visible: Bool) {
        self.document = doc
        self.visible = visible
    }

    func start() {
        let rules = #"[{"trigger":{"url-filter":".*","resource-type":["image","style-sheet","script","font","media","svg-document","raw","popup"]},"action":{"type":"block"}},{"trigger":{"url-filter":"^https?:"},"action":{"type":"block"}},{"trigger":{"url-filter":"^wss?:"},"action":{"type":"block"}},{"trigger":{"url-filter":"^file:"},"action":{"type":"block"}},{"trigger":{"url-filter":"^ftp:"},"action":{"type":"block"}},{"trigger":{"url-filter":"^data:"},"action":{"type":"block"}},{"trigger":{"url-filter":"^blob:"},"action":{"type":"block"}}]"#
        WKContentRuleListStore.default().compileContentRuleList(forIdentifier: "mimori.block-resources.v1", encodedContentRuleList: rules) { [weak self] rules, error in
            guard let self, let rules, error == nil else { exit(3) }
            let config = WKWebViewConfiguration()
            config.websiteDataStore = .nonPersistent()
            config.defaultWebpagePreferences.allowsContentJavaScript = false
            config.preferences.javaScriptCanOpenWindowsAutomatically = false
            config.userContentController.add(rules)
            let size = NSRect(x: 0, y: 0, width: 920, height: self.visible ? 680 : 180)
            let browser = WKWebView(frame: size, configuration: config)
            browser.navigationDelegate = self
            browser.allowsBackForwardNavigationGestures = false
            browser.setValue(false, forKey: "drawsBackground")
            self.browser = browser
            let window = NSWindow(contentRect: size, styleMask: self.visible ? [.titled, .closable, .resizable, .miniaturizable] : [.borderless], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = browser
            window.delegate = self
            window.title = self.document.title
            self.window = window
            browser.loadHTMLString(self.document.html, baseURL: nil)
        }
        DispatchQueue.main.asyncAfter(deadline: .now() + 9) { [weak self] in
            if self?.settled != true { exit(4) }
        }
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        let initial = action.request.url?.absoluteString == "about:blank" && action.targetFrame?.isMainFrame == true
        if !loaded && initial && action.navigationType == .other {
            loaded = true
            decisionHandler(.allow)
        } else {
            decisionHandler(.cancel)
        }
    }
    func webView(_ webView: WKWebView, didFail _: WKNavigation!, withError _: Error) { exit(5) }
    func webView(_ webView: WKWebView, didFailProvisionalNavigation _: WKNavigation!, withError _: Error) { exit(5) }
    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) { exit(6) }
    func windowWillClose(_ notification: Notification) { exit(0) }

    func webView(_ webView: WKWebView, didFinish _: WKNavigation!) {
        // Predefined slider bindings use textContent, never code or markup
        // from document attributes. Page JavaScript remains disabled.
        let script = """
        for (const input of document.querySelectorAll("input[type=range][id]")) {
            const update = () => {
                for (const out of document.querySelectorAll("output[for]")) {
                    if (out.getAttribute("for") !== input.id) continue
                    let value = input.valueAsNumber * Number(out.getAttribute("data-factor") || 1)
                    if (Number.isFinite(value)) out.textContent = Number(value.toFixed(3)).toLocaleString()
                }
                for (const bar of document.querySelectorAll("[data-bar]")) {
                    if (bar.getAttribute("data-bar") !== input.id) continue
                    const pct = 100 * (input.valueAsNumber - Number(input.min || 0)) / Math.max(.001, Number(input.max || 100) - Number(input.min || 0))
                    bar.style.width = Math.max(0, Math.min(100, pct)) + "%"
                }
            }
            input.addEventListener("input", update)
            update()
        }
        return Math.ceil(document.documentElement.scrollHeight);
        """
        webView.callAsyncJavaScript(script, arguments: [:], in: nil, in: .defaultClient) { [weak self] result in
            guard let self, case .success(let raw) = result, let h = raw as? NSNumber,
                  (1...4200).contains(h.intValue) else { exit(7) }
            if self.visible {
                self.settled = true
                self.window?.center()
                self.window?.makeKeyAndOrderFront(nil)
                NSApp.activate(ignoringOtherApps: true)
                return
            }
            let height = max(180, h.intValue)
            self.window?.setContentSize(NSSize(width: 920, height: height))
            let config = WKSnapshotConfiguration()
            config.snapshotWidth = 640
            config.afterScreenUpdates = true
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.12) {
                webView.takeSnapshot(with: config) { image, error in
                    guard error == nil, let data = image?.tiffRepresentation, let bitmap = NSBitmapImageRep(data: data),
                          let png = bitmap.representation(using: .png, properties: [:]), png.count <= 1024 * 1024,
                          let output = try? JSONEncoder().encode(Result(height: height, png: png)) else { exit(8) }
                    FileHandle.standardOutput.write(output)
                    exit(0)
                }
            }
        }
    }
}

let arguments = Array(CommandLine.arguments.dropFirst())
var data = Data()
while data.count <= 262144 {
    guard let fragment = try? FileHandle.standardInput.read(upToCount: 16384), !fragment.isEmpty else { break }
    data.append(fragment)
}
guard arguments == ["--preview"] || arguments == ["--show"], data.count <= 262144,
      let document = try? JSONDecoder().decode(Document.self, from: data),
      document.title.count <= 150, document.html.utf8.count <= 180224 else { exit(2) }
MainActor.assumeIsolated {
let app = NSApplication.shared
let visible = arguments == ["--show"]
app.setActivationPolicy(visible ? .regular : .prohibited)
let viewer = Viewer(document, visible)
viewer.start()
withExtendedLifetime(viewer) { app.run() }
}
