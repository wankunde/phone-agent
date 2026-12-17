import Combine
import Foundation
import PhoneAgentCore

@MainActor
final class AppModel: ObservableObject {
    enum Phase {
        case loading
        case pairing
        case authenticated(APIClient)
    }

    @Published var phase: Phase = .loading
    @Published var deviceID = ""
    @Published var providers: [ProviderInfo] = []
    @Published var workspaces: [Workspace] = []
    @Published var sessions: [AgentSession] = []
    @Published var errorMessage: String?

    var client: APIClient? {
        if case .authenticated(let client) = phase { return client }
        return nil
    }

    func start() async {
        guard let client = APIClient.stored() else {
            phase = .pairing
            return
        }
        do {
            let me = try await client.me()
            deviceID = me.deviceId
            phase = .authenticated(client)
            try await refreshHome()
        } catch let error as APIError where error.status == 401 {
            client.clearCredentials()
            phase = .pairing
        } catch {
            errorMessage = error.localizedDescription
            phase = .pairing
        }
    }

    func pair(linkValue: String, name: String) async throws {
        guard let link = PairingLink.parse(linkValue) else {
            throw APIError(status: 0, message: "粘贴完整配对链接，其中需要 #pair=…。")
        }
        let client = APIClient(baseURL: link.serverURL)
        let result = try await client.pair(secret: link.secret, name: name.isEmpty ? "iPhone" : name)
        APIClient.remember(link.serverURL)
        deviceID = result.deviceId
        phase = .authenticated(client)
        try await refreshHome()
    }

    func refreshHome() async throws {
        guard case .authenticated(let client) = phase else { return }
        providers = try await client.providers().filter { $0.kind != .pty || $0.capabilities.terminal }
        workspaces = try await client.workspaces()
        sessions = try await client.sessions()
    }

    func addWorkspace(name: String, path: String) async throws -> Workspace {
        guard case .authenticated(let client) = phase else {
            throw APIError(status: 0, message: "设备尚未配对。")
        }
        let workspace = try await client.addWorkspace(name: name, path: path)
        workspaces.append(workspace)
        return workspace
    }

    func createSession(provider: ProviderKind, workspaceID: String, title: String) async throws -> AgentSession {
        guard case .authenticated(let client) = phase else {
            throw APIError(status: 0, message: "设备尚未配对。")
        }
        let session = try await client.createSession(
            CreateSessionRequest(provider: provider, workspaceId: workspaceID, title: title)
        )
        sessions.insert(session, at: 0)
        return session
    }

    func unpair() {
        if case .authenticated(let client) = phase {
            client.clearCredentials()
        }
        APIClient.forget()
        deviceID = ""
        sessions = []
        workspaces = []
        providers = []
        phase = .pairing
    }
}
