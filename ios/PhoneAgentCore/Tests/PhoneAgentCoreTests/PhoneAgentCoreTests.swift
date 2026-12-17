import XCTest
@testable import PhoneAgentCore

final class PhoneAgentCoreTests: XCTestCase {
    func testPairingLinkKeepsSecretOffTheRequestURL() throws {
        let link = try XCTUnwrap(PairingLink.parse("http://192.168.1.20:8787/#pair=one-time-secret"))
        XCTAssertEqual(link.serverURL.absoluteString, "http://192.168.1.20:8787")
        XCTAssertEqual(link.secret, "one-time-secret")
        XCTAssertFalse(link.serverURL.absoluteString.contains("one-time-secret"))
    }

    func testPairingLinkRejectsOtherSchemesAndMissingSecrets() {
        XCTAssertNil(PairingLink.parse("javascript://host/#pair=secret"))
        XCTAssertNil(PairingLink.parse("http://192.168.1.20:8787/"))
    }

    func testSnapshotDecodingPreservesDynamicPayloads() throws {
        let raw = """
        {
          "session": {
            "id": "session-1", "provider": "codex", "mode": "structured",
            "workspaceId": "workspace-1", "title": "Test", "status": "ready",
            "sequence": 2, "revision": 3, "createdAt": "now", "updatedAt": "now"
          },
          "approvals": [],
          "events": [{
            "sequence": 2, "type": "message.delta",
            "payload": {"itemId": "assistant", "delta": "hello"},
            "createdAt": "now"
          }],
          "capabilities": {
            "structured": true, "streaming": true, "interrupt": true,
            "approvals": true, "resume": false, "terminal": false
          }
        }
        """
        let snapshot = try JSONDecoder().decode(SessionSnapshot.self, from: Data(raw.utf8))
        XCTAssertEqual(snapshot.session.provider, .codex)
        XCTAssertEqual(snapshot.events[0].payload.stringValue("delta"), "hello")
    }

    func testWebSocketSchemeFollowsServerScheme() throws {
        let HTTP = APIClient(baseURL: try XCTUnwrap(URL(string: "http://192.168.1.20:8787")))
        XCTAssertEqual(HTTP.webSocketURL(sessionID: "abc")?.absoluteString, "ws://192.168.1.20:8787/api/sessions/abc/events")

        let HTTPS = APIClient(baseURL: try XCTUnwrap(URL(string: "https://agent.example.test")))
        XCTAssertEqual(HTTPS.webSocketURL(sessionID: "abc")?.absoluteString, "wss://agent.example.test/api/sessions/abc/events")
    }
}
