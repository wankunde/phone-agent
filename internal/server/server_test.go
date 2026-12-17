package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"phone-agent/internal/app"
	"phone-agent/internal/domain"
	"phone-agent/internal/provider"
	"phone-agent/internal/store"
)

func testServer(t *testing.T) (*httptest.Server, *http.Client, *store.Store, *app.Manager) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	manager := app.NewManager(st, provider.NewRegistry(provider.MockAdapter{}))
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	server := httptest.NewServer(New(st, manager, Config{}, nil).Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	secret := "one-time-secret"
	if err := st.AddPairing(context.Background(), secret, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	response := postJSON(t, client, server.URL, "/api/pair", server.URL, map[string]any{"secret": secret, "name": "test phone"})
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("pair status = %d", response.StatusCode)
	}
	response.Body.Close()
	return server, client, st, manager
}

func postJSON(t *testing.T, client *http.Client, base, path, origin string, body any) *http.Response {
	t.Helper()
	data, _ := json.Marshal(body)
	request, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func decodeResponse[T any](t *testing.T, response *http.Response) T {
	t.Helper()
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("HTTP %d: %s", response.StatusCode, data)
	}
	var value T
	if err := json.NewDecoder(response.Body).Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestPairedBrowserCanControlAndApproveSession(t *testing.T) {
	server, client, st, _ := testServer(t)
	workspace := decodeResponse[domain.Workspace](t, postJSON(t, client, server.URL, "/api/workspaces", server.URL, map[string]any{
		"name": "test", "path": t.TempDir(),
	}))
	session := decodeResponse[domain.Session](t, postJSON(t, client, server.URL, "/api/sessions", server.URL, map[string]any{
		"provider": "mock", "workspaceId": workspace.ID, "title": "end to end",
	}))
	postJSON(t, client, server.URL, "/api/sessions/"+session.ID+"/control", server.URL, map[string]any{"action": "acquire"}).Body.Close()

	parsed, _ := url.Parse(server.URL)
	header := http.Header{}
	for _, cookie := range client.Jar.Cookies(parsed) {
		header.Add("Cookie", cookie.Name+"="+cookie.Value)
	}
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/sessions/" + session.ID + "/events"
	connection, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetReadDeadline(time.Now().Add(4 * time.Second))
	var envelope struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := connection.ReadJSON(&envelope); err != nil || envelope.Type != "snapshot" {
		t.Fatalf("initial message: %#v %v", envelope, err)
	}

	command := decodeResponse[domain.Command](t, postJSON(t, client, server.URL, "/api/sessions/"+session.ID+"/commands", server.URL, map[string]any{
		"id": "request-approval", "kind": "turn", "payload": map[string]any{"text": "please approve"},
	}))
	if command.Status != "dispatched" {
		t.Fatalf("command status = %q", command.Status)
	}
	var approval domain.Approval
	for approval.ID == "" {
		if err := connection.ReadJSON(&envelope); err != nil {
			events, _ := st.EventsAfter(context.Background(), session.ID, 0, 100)
			t.Fatalf("waiting for approval: %v; persisted events: %#v", err, events)
		}
		if envelope.Type == "event" {
			var event domain.SessionEvent
			_ = json.Unmarshal(envelope.Data, &event)
			if event.Type == "approval.requested" {
				_ = json.Unmarshal(event.Payload, &approval)
			}
		}
	}
	decision := postJSON(t, client, server.URL, "/api/approvals/"+approval.ID+"/decision", server.URL, map[string]any{"decision": "approve"})
	if decision.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(decision.Body)
		t.Fatalf("approval decision: HTTP %d: %s", decision.StatusCode, data)
	}
	decision.Body.Close()
	completed := false
	for !completed {
		if err := connection.ReadJSON(&envelope); err != nil {
			events, _ := st.EventsAfter(context.Background(), session.ID, 0, 100)
			t.Fatalf("waiting for completion: %v; persisted events: %#v", err, events)
		}
		if envelope.Type == "event" {
			var event domain.SessionEvent
			_ = json.Unmarshal(envelope.Data, &event)
			completed = event.Type == "turn.completed"
		}
	}
	devices, err := st.Devices(context.Background())
	if err != nil || len(devices) != 1 {
		t.Fatalf("devices = %#v, %v", devices, err)
	}
	request, _ := http.NewRequest(http.MethodDelete, server.URL+"/api/devices/"+devices[0].ID, nil)
	request.Header.Set("Origin", server.URL)
	response, err := client.Do(request)
	if err != nil || response.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke response = %#v, %v", response, err)
	}
	response.Body.Close()
	_ = connection.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := connection.ReadMessage(); err == nil {
		t.Fatal("revoked device kept receiving events")
	}
}

func TestMutationRejectsAnotherOriginAndPairingCannotBeReplayed(t *testing.T) {
	server, client, st, _ := testServer(t)
	response := postJSON(t, client, server.URL, "/api/workspaces", "https://attacker.example", map[string]any{
		"name": "bad", "path": t.TempDir(),
	})
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d, want 403", response.StatusCode)
	}
	response.Body.Close()
	response = postJSON(t, http.DefaultClient, server.URL, "/api/pair", server.URL, map[string]any{"secret": "one-time-secret"})
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replayed pair status = %d, want 401", response.StatusCode)
	}
	response.Body.Close()
	if _, err := st.Authenticate(context.Background(), "invalid", time.Now()); err == nil {
		t.Fatal("invalid credential authenticated")
	}
}
