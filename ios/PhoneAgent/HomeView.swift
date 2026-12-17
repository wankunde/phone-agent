import PhoneAgentCore
import SwiftUI

struct HomeView: View {
    @ObservedObject var app: AppModel
    @State private var selectedSession: AgentSession?
    @State private var showNewSession = false
    @State private var showDevices = false

    var body: some View {
        NavigationStack {
            List {
                if app.sessions.isEmpty {
                    ContentUnavailableView {
                        Label("还没有会话", systemImage: "terminal")
                    } description: {
                        Text("选择电脑上已存在的目录，然后启动 Agent。")
                    } actions: {
                        Button("启动第一个会话") { showNewSession = true }
                            .buttonStyle(.borderedProminent)
                    }
                    .listRowBackground(Color.clear)
                } else {
                    ForEach(app.sessions) { session in
                        Button {
                            selectedSession = session
                        } label: {
                            SessionRow(session: session, workspaces: app.workspaces)
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
            .refreshable {
                try? await app.refreshHome()
            }
            .navigationTitle("Agents")
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button { showDevices = true } label: {
                        Image(systemName: "lock.shield")
                    }
                    .accessibilityLabel("设备与安全")
                }
                ToolbarItem(placement: .primaryAction) {
                    Button { showNewSession = true } label: {
                        Image(systemName: "plus")
                    }
                    .accessibilityLabel("新建会话")
                }
            }
            .task {
                try? await app.refreshHome()
            }
            .sheet(item: $selectedSession) { session in
                if let client = app.client {
                    SessionScreen(
                        client: client,
                        sessionID: session.id,
                        deviceID: app.deviceID,
                        onChanged: { try? await app.refreshHome() }
                    )
                }
            }
            .sheet(isPresented: $showNewSession) {
                NewSessionView(app: app)
            }
            .sheet(isPresented: $showDevices) {
                DevicesView(app: app)
            }
            .alert("请求失败", isPresented: Binding(
                get: { app.errorMessage != nil },
                set: { if !$0 { app.errorMessage = nil } }
            )) {
                Button("好", role: .cancel) { app.errorMessage = nil }
            } message: {
                Text(app.errorMessage ?? "")
            }
        }
    }
}

private struct SessionRow: View {
    let session: AgentSession
    let workspaces: [Workspace]

    var body: some View {
        HStack(spacing: 13) {
            Image(systemName: icon)
                .font(.title3)
                .foregroundStyle(tint)
                .frame(width: 36, height: 36)
                .background(tint.opacity(0.14), in: RoundedRectangle(cornerRadius: 10))
            VStack(alignment: .leading, spacing: 4) {
                Text(session.title)
                    .font(.headline)
                    .lineLimit(1)
                Text("\(session.provider.displayName) · \(session.status.replacingOccurrences(of: "_", with: " "))")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                if let workspace = workspaces.first(where: { $0.id == session.workspaceId }) {
                    Text(workspace.path)
                        .font(.caption2.monospaced())
                        .foregroundStyle(.tertiary)
                        .lineLimit(1)
                }
            }
            Spacer()
            Image(systemName: "chevron.right")
                .font(.caption.bold())
                .foregroundStyle(.tertiary)
        }
        .contentShape(Rectangle())
        .padding(.vertical, 4)
    }

    private var icon: String {
        switch session.provider {
        case .codex: "chevron.left.forwardslash.chevron.right"
        case .claude: "sparkles"
        case .pty: "terminal"
        case .mock: "testtube.2"
        }
    }

    private var tint: Color {
        switch session.provider {
        case .codex: .blue
        case .claude: .orange
        case .pty: .green
        case .mock: .purple
        }
    }
}

struct NewSessionView: View {
    @ObservedObject var app: AppModel
    @Environment(\.dismiss) private var dismiss
    @State private var provider: ProviderKind = .mock
    @State private var workspaceID = ""
    @State private var title = ""
    @State private var directoryName = ""
    @State private var directoryPath = ""
    @State private var saving = false
    @State private var error = ""

    private var availableProviders: [ProviderInfo] {
        app.providers.filter { info in
            info.mode == .pty ? info.capabilities.terminal : info.capabilities.structured
        }
    }

    var body: some View {
        NavigationStack {
            Form {
                Section("运行方式") {
                    Picker("Provider", selection: $provider) {
                        ForEach(availableProviders) { info in
                            Text(info.kind.displayName).tag(info.kind)
                        }
                    }
                    TextField("会话标题（可选）", text: $title)
                }

                Section("工作目录") {
                    Picker("目录", selection: $workspaceID) {
                        Text("请选择…").tag("")
                        ForEach(app.workspaces) { item in
                            Text("\(item.name) — \(item.path)").tag(item.id)
                        }
                    }
                    Text("运行的就是这个已有目录；iPhone 不选择、创建或上传电脑文件。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }

                Section("注册已有的电脑目录") {
                    TextField("显示名称", text: $directoryName)
                        .textInputAutocapitalization(.never)
                    TextField("/absolute/path/on/computer", text: $directoryPath)
                        .font(.system(.body, design: .monospaced))
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                    Button("注册目录") {
                        Task { await addWorkspace() }
                    }
                    .disabled(directoryPath.trimmingCharacters(in: .whitespaces).isEmpty)
                }

                if !error.isEmpty {
                    Section {
                        Text(error).foregroundStyle(.red)
                    }
                }
            }
            .navigationTitle("新建会话")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("取消") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button(saving ? "启动中…" : "启动") {
                        Task { await create() }
                    }
                    .disabled(saving || workspaceID.isEmpty)
                }
            }
            .task {
                try? await app.refreshHome()
                if workspaceID.isEmpty { workspaceID = app.workspaces.first?.id ?? "" }
                if !availableProviders.contains(where: { $0.kind == provider }) {
                    provider = availableProviders.first?.kind ?? .mock
                }
            }
        }
    }

    private func addWorkspace() async {
        error = ""
        do {
            let workspace = try await app.addWorkspace(name: directoryName, path: directoryPath)
            workspaceID = workspace.id
            directoryName = ""
            directoryPath = ""
        } catch {
            self.error = error.localizedDescription
        }
    }

    private func create() async {
        saving = true
        error = ""
        defer { saving = false }
        do {
            _ = try await app.createSession(provider: provider, workspaceID: workspaceID, title: title)
            dismiss()
        } catch {
            self.error = error.localizedDescription
        }
    }
}

struct DevicesView: View {
    @ObservedObject var app: AppModel
    @Environment(\.dismiss) private var dismiss
    @State private var devices: [Device] = []
    @State private var error = ""

    var body: some View {
        NavigationStack {
            List {
                Section {
                    ForEach(devices) { device in
                        HStack {
                            VStack(alignment: .leading, spacing: 3) {
                                Text(device.name).font(.headline)
                                Text(device.id).font(.caption2.monospaced()).foregroundStyle(.secondary)
                            }
                            Spacer()
                            if device.revoked {
                                Text("已撤销").foregroundStyle(.secondary)
                            } else {
                                Button("撤销", role: .destructive) {
                                    Task { await revoke(device.id) }
                                }
                            }
                        }
                    }
                } header: {
                    Text("已配对设备")
                } footer: {
                    Text("撤销后服务器会立即关闭该设备的实时连接。")
                }

                if !error.isEmpty {
                    Section { Text(error).foregroundStyle(.red) }
                }

                Section {
                    Button("仅在此 iPhone 上取消配对", role: .destructive) {
                        app.unpair()
                        dismiss()
                    }
                }
            }
            .navigationTitle("设备与安全")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("完成") { dismiss() }
                }
            }
            .task { await load() }
        }
    }

    private func load() async {
        guard let client = app.client else { return }
        do { devices = try await client.devices() }
        catch { self.error = error.localizedDescription }
    }

    private func revoke(_ id: String) async {
        guard let client = app.client else { return }
        do {
            try await client.revoke(deviceID: id)
            await load()
        } catch {
            self.error = error.localizedDescription
        }
    }
}
