import AVFoundation
import SwiftUI

struct PairingView: View {
    @ObservedObject var app: AppModel
    @State private var link = ""
    @State private var name = "iPhone"
    @State private var pairing = false
    @State private var showScanner = false

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    VStack(alignment: .leading, spacing: 12) {
                        Image(systemName: "iphone.gen3.radiowaves.left.and.right")
                            .font(.system(size: 42, weight: .medium))
                            .foregroundStyle(.tint)
                        Text("连接电脑上的 Phone Agent")
                            .font(.title2.bold())
                        Text("扫描电脑终端里的二维码，或粘贴完整的一次性配对链接。链接中的秘密只保存在当前 iPhone 的配对请求里。")
                            .foregroundStyle(.secondary)
                    }
                    .padding(.vertical, 8)
                }

                Section("配对链接") {
                    TextEditor(text: $link)
                        .font(.system(.footnote, design: .monospaced))
                        .frame(minHeight: 88)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                    Button {
                        showScanner = true
                    } label: {
                        Label("扫描电脑上的二维码", systemImage: "qrcode.viewfinder")
                    }
                }

                Section("此设备") {
                    TextField("设备名称", text: $name)
                }

                Section {
                    Button {
                        Task { await pair() }
                    } label: {
                        HStack {
                            Spacer()
                            if pairing {
                                ProgressView()
                            }
                            Text(pairing ? "正在配对…" : "安全配对")
                                .bold()
                            Spacer()
                        }
                    }
                    .disabled(pairing || link.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                } footer: {
                    Text("只在你本人控制的可信局域网或 HTTPS 地址上配对。")
                }
            }
            .navigationTitle("Phone Agent")
            .alert("无法配对", isPresented: Binding(
                get: { app.errorMessage != nil },
                set: { if !$0 { app.errorMessage = nil } }
            )) {
                Button("好", role: .cancel) { app.errorMessage = nil }
            } message: {
                Text(app.errorMessage ?? "")
            }
            .sheet(isPresented: $showScanner) {
                NavigationStack {
                    QRScannerView { value in
                        link = value
                        showScanner = false
                    }
                    .ignoresSafeArea(edges: .bottom)
                    .navigationTitle("扫描配对二维码")
                    .navigationBarTitleDisplayMode(.inline)
                    .toolbar {
                        ToolbarItem(placement: .cancellationAction) {
                            Button("关闭") { showScanner = false }
                        }
                    }
                }
            }
        }
    }

    private func pair() async {
        pairing = true
        defer { pairing = false }
        do {
            try await app.pair(linkValue: link, name: name)
            link = ""
        } catch {
            app.errorMessage = error.localizedDescription
        }
    }
}
