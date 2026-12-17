import PhoneAgentCore
import SwiftUI
import UIKit
import WebKit

struct TerminalWebView: UIViewRepresentable {
    let events: [SessionEvent]
    let enabled: Bool
    let sendInput: (String) -> Void
    let sendResize: (Int, Int) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(sendInput: sendInput, sendResize: sendResize)
    }

    func makeUIView(context: Context) -> WKWebView {
        let configuration = WKWebViewConfiguration()
        configuration.userContentController.add(context.coordinator, name: "input")
        configuration.userContentController.add(context.coordinator, name: "resize")
        let webView = WKWebView(frame: .zero, configuration: configuration)
        webView.navigationDelegate = context.coordinator
        webView.isOpaque = false
        webView.backgroundColor = UIColor(red: 11 / 255, green: 15 / 255, blue: 19 / 255, alpha: 1)
        webView.scrollView.isScrollEnabled = false
        context.coordinator.webView = webView
        if let url = Bundle.main.url(forResource: "terminal", withExtension: "html", subdirectory: "Terminal") {
            webView.loadFileURL(url, allowingReadAccessTo: url.deletingLastPathComponent())
        }
        return webView
    }

    func updateUIView(_ webView: WKWebView, context: Context) {
        context.coordinator.setEnabled(enabled)
        context.coordinator.update(events: events)
    }

    static func dismantleUIView(_ webView: WKWebView, coordinator: Coordinator) {
        webView.configuration.userContentController.removeScriptMessageHandler(forName: "input")
        webView.configuration.userContentController.removeScriptMessageHandler(forName: "resize")
    }

    final class Coordinator: NSObject, WKNavigationDelegate, WKScriptMessageHandler {
        weak var webView: WKWebView?
        private let sendInput: (String) -> Void
        private let sendResize: (Int, Int) -> Void
        private var ready = false
        private var enabled = false
        private var lastSequence: Int64 = 0
        private var pending: [String] = []

        init(sendInput: @escaping (String) -> Void, sendResize: @escaping (Int, Int) -> Void) {
            self.sendInput = sendInput
            self.sendResize = sendResize
        }

        func update(events: [SessionEvent]) {
            for event in events where event.sequence > lastSequence && event.type == "pty.output" {
                if let data = event.payload.stringValue("data") {
                    pending.append(data)
                }
                lastSequence = event.sequence
            }
            flush()
        }

        func setEnabled(_ value: Bool) {
            guard enabled != value else { return }
            enabled = value
            webView?.evaluateJavaScript("window.phoneAgentSetEnabled(\(value ? "true" : "false"))")
        }

        private func flush() {
            guard ready, !pending.isEmpty,
                  let data = try? JSONSerialization.data(withJSONObject: pending),
                  let json = String(data: data, encoding: .utf8)
            else { return }
            webView?.evaluateJavaScript("window.phoneAgentWrite(\(json))")
            pending.removeAll(keepingCapacity: true)
        }

        func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
            ready = true
            flush()
            webView.evaluateJavaScript("window.phoneAgentSetEnabled(\(enabled ? "true" : "false"))")
        }

        func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
            guard enabled else { return }
            if message.name == "input", let value = message.body as? String {
                sendInput(value)
            } else if message.name == "resize",
                      let body = message.body as? [String: Any],
                      let columns = (body["cols"] as? NSNumber)?.intValue,
                      let rows = (body["rows"] as? NSNumber)?.intValue
            {
                sendResize(columns, rows)
            }
        }
    }
}
