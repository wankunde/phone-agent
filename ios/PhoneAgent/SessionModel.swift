import Combine
import Foundation
import PhoneAgentCore

@MainActor
final class SessionModel: ObservableObject {
    @Published var snapshot: SessionSnapshot?
    @Published var connected = false
    @Published var errorMessage: String?
    @Published var busy = false

    let client: APIClient
    let sessionID: String
    let deviceID: String
    private var streamTask: Task<Void, Never>?
    private var terminalTail: Task<Void, Error>?

    init(client: APIClient, sessionID: String, deviceID: String) {
        self.client = client
        self.sessionID = sessionID
        self.deviceID = deviceID
    }

    var holdsControl: Bool {
        guard let lease = snapshot?.session.control,
              !lease.local,
              lease.deviceId == deviceID
        else { return false }
        return Self.parseDate(lease.expiresAt).map { $0 > Date() } ?? false
    }

    func start() async {
        guard streamTask == nil else { return }
        do { try await refresh() }
        catch { errorMessage = error.localizedDescription }
        streamTask = Task { [weak self] in
            await self?.receiveLoop()
        }
    }

    func stop() {
        streamTask?.cancel()
        streamTask = nil
    }

    func refresh() async throws {
        snapshot = try await client.snapshot(sessionID: sessionID)
    }

    func acquireControl(action: String = "acquire") async throws {
        _ = try await client.control(sessionID: sessionID, action: action)
        try await refresh()
    }

    func releaseControl() async throws {
        try await client.releaseControl(sessionID: sessionID)
        try await refresh()
    }

    func resume() async throws {
        _ = try await client.resume(sessionID: sessionID)
        try await refresh()
    }

    func sendTurn(_ text: String) async throws {
        try await ensureControl()
        _ = try await client.send(sessionID: sessionID, kind: "turn", payload: .object(["text": .string(text)]))
    }

    func interrupt() async throws {
        try await ensureControl()
        _ = try await client.send(sessionID: sessionID, kind: "interrupt", payload: .object([:]))
    }

    func sendTerminalInput(_ value: String) async throws {
        try await enqueueTerminal { [client, sessionID] in
            try await self.ensureTerminalControl()
            let encoded = Data(value.utf8).base64EncodedString()
            _ = try await client.send(
                sessionID: sessionID,
                kind: "pty.input",
                payload: .object(["data": .string(encoded)])
            )
        }
    }

    func resizeTerminal(columns: Int, rows: Int) async throws {
        try await enqueueTerminal { [client, sessionID] in
            try await self.ensureTerminalControl()
            _ = try await client.send(
                sessionID: sessionID,
                kind: "pty.resize",
                payload: .object(["cols": .number(Double(columns)), "rows": .number(Double(rows))])
            )
        }
    }

    private func enqueueTerminal(_ operation: @escaping @MainActor () async throws -> Void) async throws {
        let previous = terminalTail
        let task = Task { @MainActor in
            _ = await previous?.result
            try await operation()
        }
        terminalTail = task
        try await task.value
    }

    func decide(_ approval: Approval, approve: Bool) async throws {
        try await ensureControl()
        try await client.decide(approvalID: approval.id, approve: approve)
    }

    func changes() async throws -> WorkspaceChanges {
        try await client.changes(sessionID: sessionID)
    }

    private func ensureControl() async throws {
        if !holdsControl {
            try await acquireControl()
        }
    }

    private func ensureTerminalControl() async throws {
        if let lease = snapshot?.session.control,
           !lease.local,
           lease.deviceId == deviceID,
           let expires = Self.parseDate(lease.expiresAt),
           expires.timeIntervalSinceNow > 2
        {
            return
        }
        try await acquireControl()
    }

    private func receiveLoop() async {
        var attempt = 0
        while !Task.isCancelled {
            guard let socket = client.eventSocket(sessionID: sessionID) else { return }
            socket.resume()
            do {
                while !Task.isCancelled {
                    let message = try await socket.receive()
                    let data: Data
                    switch message {
                    case .data(let value): data = value
                    case .string(let value): data = Data(value.utf8)
                    @unknown default: continue
                    }
                    handle(data)
                    connected = true
                    attempt = 0
                }
            } catch {
                connected = false
                socket.cancel(with: .goingAway, reason: nil)
            }
            if Task.isCancelled { break }
            attempt += 1
            let delay = min(8, Int(pow(2, Double(attempt))) / 2)
            try? await Task.sleep(for: .seconds(max(1, delay)))
            do { try await refresh() } catch {}
        }
        connected = false
    }

    private func handle(_ data: Data) {
        struct Header: Decodable { let type: String }
        guard let header = try? JSONDecoder().decode(Header.self, from: data) else { return }
        switch header.type {
        case "snapshot":
            struct Envelope: Decodable { let data: SessionSnapshot }
            if let envelope = try? JSONDecoder().decode(Envelope.self, from: data) {
                snapshot = envelope.data
            }
        case "event":
            struct Envelope: Decodable { let data: SessionEvent }
            guard let envelope = try? JSONDecoder().decode(Envelope.self, from: data) else { return }
            apply(envelope.data)
        default:
            break
        }
    }

    private func apply(_ event: SessionEvent) {
        guard var current = snapshot,
              !current.events.contains(where: { $0.sequence == event.sequence })
        else { return }
        var events = current.events
        events.append(event)
        if events.count > 400 { events.removeFirst(events.count - 400) }
        var approvals = current.approvals
        if event.type == "approval.requested" {
            if let value: Approval = decode(event.payload) {
                approvals.removeAll { $0.id == value.id }
                approvals.append(value)
            }
        } else if event.type == "approval.decided" {
            if let value: Approval = decode(event.payload),
               let index = approvals.firstIndex(where: { $0.id == value.id }) {
                approvals[index] = value
            }
        }
        current = SessionSnapshot(
            session: current.session,
            approvals: approvals,
            events: events,
            capabilities: current.capabilities
        )
        snapshot = current
        if ["turn.completed", "approval.decided", "control.changed", "session.closed", "session.resumed"].contains(event.type) {
            Task { [weak self] in
                try? await Task.sleep(for: .milliseconds(100))
                try? await self?.refresh()
            }
        }
    }

    private func decode<T: Decodable>(_ value: JSONValue) -> T? {
        guard let data = try? JSONEncoder().encode(value) else { return nil }
        return try? JSONDecoder().decode(T.self, from: data)
    }

    private static func parseDate(_ value: String) -> Date? {
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = fractional.date(from: value) { return date }
        return ISO8601DateFormatter().date(from: value)
    }
}
