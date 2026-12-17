import PhoneAgentCore
import SwiftUI

struct SessionScreen: View {
    @StateObject private var model: SessionModel
    @Environment(\.dismiss) private var dismiss
    @State private var draft = ""
    @State private var showChanges = false
    @State private var changes: WorkspaceChanges?
    @State private var loadingChanges = false
    private let onChanged: () async -> Void

    init(client: APIClient, sessionID: String, deviceID: String, onChanged: @escaping () async -> Void) {
        _model = StateObject(wrappedValue: SessionModel(client: client, sessionID: sessionID, deviceID: deviceID))
        self.onChanged = onChanged
    }

    var body: some View {
        NavigationStack {
            Group {
                if let snapshot = model.snapshot {
                    content(snapshot)
                } else {
                    ProgressView("载入会话…")
                }
            }
            .navigationTitle(model.snapshot?.session.title ?? "Session")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("关闭") {
                        model.stop()
                        dismiss()
                    }
                }
                ToolbarItemGroup(placement: .primaryAction) {
                    Button {
                        Task { try? await model.acquireControl(action: "renew") }
                    } label: {
                        Image(systemName: model.connected ? "bolt.horizontal.circle.fill" : "bolt.slash")
                            .foregroundStyle(model.connected ? .green : .secondary)
                    }
                    .accessibilityLabel("刷新控制权")
                    Button {
                        Task {
                            loadingChanges = true
                            defer { loadingChanges = false }
                            do {
                                changes = try await model.changes()
                                showChanges = true
                            } catch {
                                model.errorMessage = error.localizedDescription
                            }
                        }
                    } label: {
                        if loadingChanges { ProgressView() }
                        else { Image(systemName: "doc.text.magnifyingglass") }
                    }
                    .accessibilityLabel("查看 Git 差异")
                }
            }
            .task {
                await model.start()
                await onChanged()
            }
            .task(id: model.holdsControl) {
                guard model.holdsControl else { return }
                while !Task.isCancelled {
                    try? await Task.sleep(for: .seconds(25))
                    guard model.holdsControl else { return }
                    _ = try? await model.acquireControl(action: "renew")
                }
            }
            .alert("操作失败", isPresented: Binding(
                get: { model.errorMessage != nil },
                set: { if !$0 { model.errorMessage = nil } }
            )) {
                Button("好", role: .cancel) { model.errorMessage = nil }
            } message: {
                Text(model.errorMessage ?? "")
            }
            .sheet(isPresented: $showChanges) {
                ChangesView(changes: changes)
            }
        }
    }

    @ViewBuilder
    private func content(_ snapshot: SessionSnapshot) -> some View {
        VStack(spacing: 0) {
            SessionStatusBar(model: model, snapshot: snapshot)
            if snapshot.session.mode == .pty {
                TerminalWebView(
                    events: snapshot.events,
                    enabled: model.holdsControl,
                    sendInput: { value in
                        Task {
                            do { try await model.sendTerminalInput(value) }
                            catch { model.errorMessage = error.localizedDescription }
                        }
                    },
                    sendResize: { columns, rows in
                        Task {
                            do { try await model.resizeTerminal(columns: columns, rows: rows) }
                            catch { model.errorMessage = error.localizedDescription }
                        }
                    }
                )
                .id(snapshot.session.id)
                .overlay(alignment: .bottom) {
                    if !model.holdsControl {
                        Text("只读 · 点击“取得控制”后输入")
                            .font(.caption)
                            .padding(.horizontal, 12)
                            .padding(.vertical, 7)
                            .background(.ultraThinMaterial, in: Capsule())
                            .padding(.bottom, 12)
                    }
                }
            } else {
                StructuredConversation(model: model)
                ComposerView(model: model, draft: $draft)
            }
        }
    }
}

private struct SessionStatusBar: View {
    @ObservedObject var model: SessionModel
    let snapshot: SessionSnapshot

    var body: some View {
        VStack(spacing: 8) {
            HStack(spacing: 8) {
                Circle()
                    .fill(statusColor)
                    .frame(width: 8, height: 8)
                Text(snapshot.session.provider.displayName)
                    .font(.caption.bold())
                Text(snapshot.session.status.replacingOccurrences(of: "_", with: " "))
                    .font(.caption)
                    .foregroundStyle(.secondary)
                Spacer()
                if snapshot.capabilities.resume,
                   snapshot.session.providerSessionId != nil,
                   ["interrupted", "failed", "closed"].contains(snapshot.session.status)
                {
                    Button("恢复会话") {
                        Task {
                            do { try await model.resume() }
                            catch { model.errorMessage = error.localizedDescription }
                        }
                    }
                    .font(.caption.bold())
                }
                if model.holdsControl {
                    Button("释放控制") {
                        Task {
                            do { try await model.releaseControl() }
                            catch { model.errorMessage = error.localizedDescription }
                        }
                    }
                    .font(.caption)
                    .buttonStyle(.bordered)
                } else {
                    Button("取得控制") {
                        Task {
                            do { try await model.acquireControl() }
                            catch { model.errorMessage = error.localizedDescription }
                        }
                    }
                    .font(.caption)
                    .buttonStyle(.borderedProminent)
                }
            }
            if !model.holdsControl {
                HStack {
                    Image(systemName: "eye")
                    Text(controlMessage)
                    Spacer()
                }
                .font(.caption2)
                .foregroundStyle(.secondary)
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 9)
        .background(Color(uiColor: .secondarySystemBackground))
    }

    private var controlMessage: String {
        guard let lease = snapshot.session.control else {
            return "当前没有设备在操作，可以取得控制。"
        }
        return lease.local ? "电脑端持有控制权。" : "另一台已配对设备持有控制权。"
    }

    private var statusColor: Color {
        switch snapshot.session.status {
        case "running": .green
        case "waiting_approval": .orange
        case "failed": .red
        default: .secondary
        }
    }
}

private struct StructuredConversation: View {
    @ObservedObject var model: SessionModel

    var body: some View {
        if let snapshot = model.snapshot {
            let blocks = makeBlocks(snapshot.events)
            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 14) {
                        if blocks.isEmpty && snapshot.approvals.isEmpty {
                            Text("会话已就绪，发送一条消息开始操作。")
                                .font(.callout)
                                .foregroundStyle(.secondary)
                                .frame(maxWidth: .infinity)
                                .padding(.top, 70)
                        }
                        ForEach(blocks) { block in
                            MessageBlockView(block: block)
                        }
                        ForEach(snapshot.approvals) { approval in
                            ApprovalCard(model: model, approval: approval)
                        }
                        Color.clear.frame(height: 1).id("bottom")
                    }
                    .padding(14)
                }
                .background(Color(uiColor: .systemGroupedBackground))
                .onChange(of: snapshot.events.last?.sequence) {
                    withAnimation { proxy.scrollTo("bottom", anchor: .bottom) }
                }
            }
        }
    }
}

private struct Block: Identifiable {
    let id: Int
    var kind: String
    var text: String
    var title: String?
}

private func makeBlocks(_ events: [SessionEvent]) -> [Block] {
    var blocks: [Block] = []
    for event in events {
        if event.type == "message.user" {
            blocks.append(Block(id: Int(event.sequence), kind: "user", text: event.payload.stringValue("text") ?? ""))
        } else if event.type == "message.delta" {
            let delta = event.payload.stringValue("delta") ?? ""
            if let last = blocks.indices.last, blocks[last].kind == "assistant" {
                blocks[last].text += delta
            } else {
                blocks.append(Block(id: Int(event.sequence), kind: "assistant", text: delta))
            }
        } else if event.type == "tool.started" {
            let title = event.payload.stringValue("name") ?? "Tool"
            blocks.append(Block(id: Int(event.sequence), kind: "tool", text: event.payload.prettyPrinted, title: title))
        } else if event.type == "error" || event.type == "session.failed" {
            blocks.append(
                Block(
                    id: Int(event.sequence),
                    kind: "error",
                    text: event.payload.stringValue("message") ?? "Provider 返回错误。"
                )
            )
        }
    }
    return blocks
}

private struct MessageBlockView: View {
    let block: Block

    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            Text(label)
                .font(.caption2.bold())
                .foregroundStyle(.secondary)
            if let title = block.title {
                Text(title).font(.subheadline.bold())
            }
            Text(block.text)
                .font(block.kind == "tool" ? .system(.caption, design: .monospaced) : .body)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(12)
        .frame(maxWidth: block.kind == "user" ? 310 : .infinity, alignment: .leading)
        .background(background, in: RoundedRectangle(cornerRadius: 14))
        .frame(maxWidth: .infinity, alignment: block.kind == "user" ? .trailing : .leading)
    }

    private var label: String {
        switch block.kind {
        case "user": "你"
        case "assistant": "Agent"
        case "tool": "工具"
        default: "错误"
        }
    }

    private var background: Color {
        switch block.kind {
        case "user": Color.accentColor.opacity(0.18)
        case "error": Color.red.opacity(0.13)
        default: Color(uiColor: .secondarySystemGroupedBackground)
        }
    }
}

private struct ApprovalCard: View {
    @ObservedObject var model: SessionModel
    let approval: Approval

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Image(systemName: "exclamationmark.triangle.fill")
                    .foregroundStyle(.orange)
                Text(approval.title).font(.headline)
                Spacer()
                Text(statusName)
                    .font(.caption2.bold())
                    .foregroundStyle(statusColor)
            }
            Text(approval.detail.prettyPrinted)
                .font(.system(.caption, design: .monospaced))
                .textSelection(.enabled)
                .padding(10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color(uiColor: .tertiarySystemGroupedBackground), in: RoundedRectangle(cornerRadius: 8))
            if approval.status == "pending" {
                HStack {
                    Button("拒绝", role: .destructive) {
                        Task { await decide(false) }
                    }
                    .buttonStyle(.bordered)
                    Button("仅批准所示操作") {
                        Task { await decide(true) }
                    }
                    .buttonStyle(.borderedProminent)
                }
                .disabled(model.busy)
            }
        }
        .padding(14)
        .background(Color.orange.opacity(0.11), in: RoundedRectangle(cornerRadius: 15))
        .overlay(RoundedRectangle(cornerRadius: 15).stroke(Color.orange.opacity(0.35)))
    }

    private var statusName: String {
        switch approval.status {
        case "approved": "已批准"
        case "denied": "已拒绝"
        case "canceled": "已取消"
        default: "等待决定"
        }
    }

    private var statusColor: Color {
        approval.status == "approved" ? .green : approval.status == "denied" ? .red : .orange
    }

    private func decide(_ approve: Bool) async {
        model.busy = true
        defer { model.busy = false }
        do { try await model.decide(approval, approve: approve) }
        catch { model.errorMessage = error.localizedDescription }
    }
}

private struct ComposerView: View {
    @ObservedObject var model: SessionModel
    @Binding var draft: String

    var body: some View {
        HStack(alignment: .bottom, spacing: 8) {
            TextField("告诉 Agent 要做什么…", text: $draft, axis: .vertical)
                .lineLimit(1...5)
                .padding(.vertical, 8)
                .padding(.horizontal, 11)
                .background(Color(uiColor: .secondarySystemBackground), in: RoundedRectangle(cornerRadius: 14))
            if model.snapshot?.session.status == "running" {
                Button {
                    Task {
                        do { try await model.interrupt() }
                        catch { model.errorMessage = error.localizedDescription }
                    }
                } label: {
                    Image(systemName: "stop.fill")
                }
                .buttonStyle(.bordered)
                .tint(.red)
            }
            Button {
                let value = draft.trimmingCharacters(in: .whitespacesAndNewlines)
                guard !value.isEmpty else { return }
                draft = ""
                Task {
                    do { try await model.sendTurn(value) }
                    catch {
                        draft = value
                        model.errorMessage = error.localizedDescription
                    }
                }
            } label: {
                Image(systemName: "arrow.up")
                    .font(.headline)
                    .frame(width: 28, height: 28)
            }
            .buttonStyle(.borderedProminent)
            .disabled(draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || model.busy)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .background(.bar)
    }
}

private struct ChangesView: View {
    @Environment(\.dismiss) private var dismiss
    let changes: WorkspaceChanges?

    var body: some View {
        NavigationStack {
            Group {
                if let changes, changes.available {
                    List {
                        Section("文件") {
                            if changes.files.isEmpty {
                                Text("工作区没有未提交的变化。").foregroundStyle(.secondary)
                            }
                            ForEach(changes.files, id: \.path) { file in
                                HStack {
                                    Text(file.status)
                                        .font(.caption.bold())
                                        .foregroundStyle(.orange)
                                    Text(file.path).font(.caption.monospaced())
                                }
                            }
                        }
                        if !changes.diff.isEmpty {
                            Section("只读差异") {
                                Text(changes.diff)
                                    .font(.system(.caption2, design: .monospaced))
                                    .textSelection(.enabled)
                            }
                            if changes.truncated {
                                Section { Text("差异超过 1 MiB，已截断。").foregroundStyle(.orange) }
                            }
                        }
                    }
                } else {
                    ContentUnavailableView(
                        "无法显示差异",
                        systemImage: "doc.questionmark",
                        description: Text(changes?.reason ?? "没有可用的 Git 工作区。")
                    )
                }
            }
            .navigationTitle("Git 差异")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("完成") { dismiss() }
                }
            }
        }
    }
}
