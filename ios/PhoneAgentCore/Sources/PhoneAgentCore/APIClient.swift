import Foundation

public struct APIError: Error, LocalizedError, Sendable {
    public let status: Int
    public let message: String

    public init(status: Int, message: String) {
        self.status = status
        self.message = message
    }

    public var errorDescription: String? { message }
}

public struct PairingLink: Equatable, Sendable {
    public let serverURL: URL
    public let secret: String

    public static func parse(_ rawValue: String) -> PairingLink? {
        guard let value = URL(string: rawValue.trimmingCharacters(in: .whitespacesAndNewlines)),
              let scheme = value.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = value.host, !host.isEmpty,
              let fragment = URLComponents(url: value, resolvingAgainstBaseURL: false)?.fragment
        else { return nil }
        let parameters = URLComponents(string: "phone-agent://pair?\(fragment)")?.queryItems ?? []
        guard let secret = parameters.first(where: { $0.name == "pair" })?.value, !secret.isEmpty else {
            return nil
        }
        var components = URLComponents()
        components.scheme = scheme
        components.host = host
        components.port = value.port
        guard let origin = components.url else { return nil }
        return PairingLink(serverURL: origin, secret: secret)
    }
}

public final class APIClient: @unchecked Sendable {
    public let baseURL: URL
    private let session: URLSession
    private let encoder: JSONEncoder
    private let decoder: JSONDecoder

    public init(baseURL: URL, session: URLSession = .shared) {
        self.baseURL = baseURL
        self.session = session
        self.encoder = JSONEncoder()
        self.decoder = JSONDecoder()
    }

    public static func stored() -> APIClient? {
        guard let value = UserDefaults.standard.string(forKey: "phoneAgent.serverURL"),
              let url = URL(string: value)
        else { return nil }
        return APIClient(baseURL: url)
    }

    public static func remember(_ url: URL) {
        UserDefaults.standard.set(url.absoluteString, forKey: "phoneAgent.serverURL")
    }

    public static func forget() {
        UserDefaults.standard.removeObject(forKey: "phoneAgent.serverURL")
    }

    public func clearCredentials() {
        guard let storage = session.configuration.httpCookieStorage else { return }
        for cookie in storage.cookies(for: baseURL) ?? [] {
            storage.deleteCookie(cookie)
        }
    }

    public func me() async throws -> Me {
        try await request(path: "/api/me")
    }

    public func pair(secret: String, name: String) async throws -> PairResult {
        try await request(path: "/api/pair", method: "POST", body: ["secret": secret, "name": name])
    }

    public func providers() async throws -> [ProviderInfo] {
        try await request(path: "/api/providers")
    }

    public func workspaces() async throws -> [Workspace] {
        try await request(path: "/api/workspaces")
    }

    public func addWorkspace(name: String, path: String) async throws -> Workspace {
        try await request(path: "/api/workspaces", method: "POST", body: ["name": name, "path": path])
    }

    public func sessions() async throws -> [AgentSession] {
        try await request(path: "/api/sessions")
    }

    public func createSession(_ value: CreateSessionRequest) async throws -> AgentSession {
        try await request(path: "/api/sessions", method: "POST", body: value)
    }

    public func snapshot(sessionID: String) async throws -> SessionSnapshot {
        try await request(path: "/api/sessions/\(sessionID)")
    }

    public func resume(sessionID: String) async throws -> AgentSession {
        try await request(path: "/api/sessions/\(sessionID)/resume", method: "POST", body: EmptyBody())
    }

    public func control(sessionID: String, action: String) async throws -> AgentSession {
        try await request(path: "/api/sessions/\(sessionID)/control", method: "POST", body: ["action": action])
    }

    public func releaseControl(sessionID: String) async throws {
        try await requestNoContent(path: "/api/sessions/\(sessionID)/control", method: "POST", body: ["action": "release"])
    }

    public func send(sessionID: String, kind: String, payload: JSONValue) async throws -> AgentCommand {
        let commandID = UUID().uuidString.lowercased()
        return try await request(
            path: "/api/sessions/\(sessionID)/commands",
            method: "POST",
            body: CommandBody(id: commandID, kind: kind, payload: payload)
        )
    }

    public func decide(approvalID: String, approve: Bool) async throws {
        try await requestNoContent(
            path: "/api/approvals/\(approvalID)/decision",
            method: "POST",
            body: ["decision": approve ? "approve" : "deny"]
        )
    }

    public func changes(sessionID: String) async throws -> WorkspaceChanges {
        try await request(path: "/api/sessions/\(sessionID)/changes")
    }

    public func devices() async throws -> [Device] {
        try await request(path: "/api/devices")
    }

    public func revoke(deviceID: String) async throws {
        try await requestNoContent(path: "/api/devices/\(deviceID)", method: "DELETE", body: EmptyBody())
    }

    public func webSocketURL(sessionID: String) -> URL? {
        guard var components = URLComponents(url: baseURL, resolvingAgainstBaseURL: false) else { return nil }
        components.scheme = baseURL.scheme == "https" ? "wss" : "ws"
        components.path = "/api/sessions/\(sessionID)/events"
        return components.url
    }

    public func eventSocket(sessionID: String) -> URLSessionWebSocketTask? {
        guard let url = webSocketURL(sessionID: sessionID) else { return nil }
        return session.webSocketTask(with: url)
    }

    private func request<Response: Decodable>(path: String, method: String = "GET") async throws -> Response {
        let data = try await perform(path: path, method: method, bodyData: nil)
        do {
            return try decoder.decode(Response.self, from: data)
        } catch {
            throw APIError(status: 0, message: "The server returned an invalid response.")
        }
    }

    private func request<Response: Decodable, Body: Encodable>(
        path: String,
        method: String,
        body: Body
    ) async throws -> Response {
        let data = try await perform(path: path, method: method, bodyData: try encoder.encode(body))
        do {
            return try decoder.decode(Response.self, from: data)
        } catch {
            throw APIError(status: 0, message: "The server returned an invalid response.")
        }
    }

    private func requestNoContent<Body: Encodable>(
        path: String,
        method: String,
        body: Body
    ) async throws {
        _ = try await perform(path: path, method: method, bodyData: try encoder.encode(body))
    }

    private func perform(path: String, method: String, bodyData: Data?) async throws -> Data {
        guard let url = URL(string: path, relativeTo: baseURL)?.absoluteURL else {
            throw APIError(status: 0, message: "Invalid server URL.")
        }
        var request = URLRequest(url: url)
        request.httpMethod = method
        request.cachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        if let bodyData {
            request.httpBody = bodyData
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse else {
            throw APIError(status: 0, message: "The server response was not HTTP.")
        }
        guard (200..<300).contains(http.statusCode) else {
            struct ErrorBody: Decodable { let error: String? }
            let message = (try? decoder.decode(ErrorBody.self, from: data).error) ?? "Request failed (\(http.statusCode))."
            throw APIError(status: http.statusCode, message: message)
        }
        return data
    }
}

private struct EmptyBody: Encodable {}

private struct CommandBody: Encodable {
    let id: String
    let kind: String
    let payload: JSONValue
}
