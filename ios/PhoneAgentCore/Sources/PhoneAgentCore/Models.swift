import Foundation

public enum JSONValue: Codable, Equatable, Sendable {
    case string(String)
    case number(Double)
    case bool(Bool)
    case object([String: JSONValue])
    case array([JSONValue])
    case null

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            self = .null
        } else if let value = try? container.decode(Bool.self) {
            self = .bool(value)
        } else if let value = try? container.decode(Double.self) {
            self = .number(value)
        } else if let value = try? container.decode(String.self) {
            self = .string(value)
        } else if let value = try? container.decode([String: JSONValue].self) {
            self = .object(value)
        } else if let value = try? container.decode([JSONValue].self) {
            self = .array(value)
        } else {
            throw DecodingError.dataCorruptedError(in: container, debugDescription: "unsupported JSON value")
        }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .string(let value):
            try container.encode(value)
        case .number(let value):
            try container.encode(value)
        case .bool(let value):
            try container.encode(value)
        case .object(let value):
            try container.encode(value)
        case .array(let value):
            try container.encode(value)
        case .null:
            try container.encodeNil()
        }
    }

    public func stringValue(_ key: String) -> String? {
        guard case .object(let object) = self else { return nil }
        if case .string(let value) = object[key] { return value }
        return nil
    }

    public var prettyPrinted: String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes]
        guard let data = try? encoder.encode(self) else { return "" }
        return String(data: data, encoding: .utf8) ?? ""
    }
}

public enum ProviderKind: String, Codable, CaseIterable, Sendable {
    case codex, claude, pty, mock

    public var displayName: String {
        switch self {
        case .codex: "Codex"
        case .claude: "Claude Code"
        case .pty: "Terminal (PTY)"
        case .mock: "Mock"
        }
    }
}

public enum SessionMode: String, Codable, Sendable {
    case structured, pty
}

public struct Capabilities: Codable, Equatable, Sendable {
    public let structured: Bool
    public let streaming: Bool
    public let interrupt: Bool
    public let approvals: Bool
    public let resume: Bool
    public let terminal: Bool
    public let unsupportedNotes: [String]?
}

public struct ProviderInfo: Codable, Identifiable, Sendable {
    public var id: ProviderKind { kind }
    public let kind: ProviderKind
    public let mode: SessionMode
    public let capabilities: Capabilities
}

public struct Workspace: Codable, Identifiable, Hashable, Sendable {
    public let id: String
    public let name: String
    public let path: String
    public let isGit: Bool
    public let createdAt: String
}

public struct ControlLease: Codable, Equatable, Sendable {
    public let deviceId: String?
    public let local: Bool
    public let expiresAt: String
}

public struct AgentSession: Codable, Identifiable, Equatable, Sendable {
    public let id: String
    public let provider: ProviderKind
    public let mode: SessionMode
    public let workspaceId: String
    public let title: String
    public let status: String
    public let sequence: Int64
    public let revision: Int64
    public let providerSessionId: String?
    public let control: ControlLease?
    public let createdAt: String
    public let updatedAt: String
}

public struct SessionEvent: Codable, Identifiable, Equatable, Sendable {
    public var id: Int64 { sequence }
    public let sequence: Int64
    public let type: String
    public let payload: JSONValue
    public let createdAt: String
}

public struct Approval: Codable, Identifiable, Equatable, Sendable {
    public let id: String
    public let sessionId: String
    public let title: String
    public let detail: JSONValue
    public let status: String
    public let decidedBy: String?
    public let createdAt: String
    public let decidedAt: String?
}

public struct SessionSnapshot: Codable, Equatable, Sendable {
    public let session: AgentSession
    public let approvals: [Approval]
    public let events: [SessionEvent]
    public let capabilities: Capabilities

    public init(
        session: AgentSession,
        approvals: [Approval],
        events: [SessionEvent],
        capabilities: Capabilities
    ) {
        self.session = session
        self.approvals = approvals
        self.events = events
        self.capabilities = capabilities
    }
}

public struct AgentCommand: Codable, Equatable, Sendable {
    public let id: String
    public let sessionId: String
    public let kind: String
    public let status: String
    public let error: String?
}

public struct Device: Codable, Identifiable, Equatable, Sendable {
    public let id: String
    public let name: String
    public let createdAt: String
    public let lastSeenAt: String?
    public let revoked: Bool
}

public struct PairResult: Codable, Equatable, Sendable {
    public let deviceId: String
    public let name: String
}

public struct Me: Codable, Equatable, Sendable {
    public let deviceId: String
}

public struct FileChange: Codable, Equatable, Sendable {
    public let path: String
    public let status: String
    public let untracked: Bool?
}

public struct WorkspaceChanges: Codable, Equatable, Sendable {
    public let available: Bool
    public let reason: String?
    public let files: [FileChange]
    public let diff: String
    public let truncated: Bool
}

public struct CreateSessionRequest: Codable, Sendable {
    public let provider: ProviderKind
    public let workspaceId: String
    public let title: String

    public init(provider: ProviderKind, workspaceId: String, title: String) {
        self.provider = provider
        self.workspaceId = workspaceId
        self.title = title
    }
}
