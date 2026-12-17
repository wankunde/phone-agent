package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"phone-agent/internal/domain"
)

func helperCommand(t *testing.T, kind string) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), kind+".sh")
	body := "#!/bin/sh\nexec \"$PHONE_AGENT_TEST_BINARY\" -test.run=TestProviderHelperProcess\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PHONE_AGENT_TEST_BINARY", binary)
	t.Setenv("PHONE_AGENT_PROVIDER_HELPER", kind)
	return script
}

func nextEvent(t *testing.T, events <-chan Event, eventType string) Event {
	t.Helper()
	deadline := time.After(4 * time.Second)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatalf("provider closed before %s", eventType)
			}
			if event.Type == eventType {
				return event
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", eventType)
		}
	}
}

func TestCodexUsesJSONRPCAndResolvesServerApproval(t *testing.T) {
	command := helperCommand(t, "codex")
	workspace := domain.Workspace{ID: "w", Path: t.TempDir()}
	run, err := (CodexAdapter{Command: command}).Start(context.Background(), domain.SessionSpec{
		Workspace: workspace, Provider: domain.ProviderCodex, Mode: domain.ModeStructured,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	if err := run.SendTurn(context.Background(), "run a command"); err != nil {
		t.Fatal(err)
	}
	approval := nextEvent(t, run.Events(), "approval.requested")
	if approval.ProviderRequestID == "" {
		t.Fatal("approval has no provider request id")
	}
	if err := run.ResolveApproval(approval.ProviderRequestID, true); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, run.Events(), "turn.completed")
}

func TestClaudeStreamsTextAndUsesHostPermissionResponse(t *testing.T) {
	command := helperCommand(t, "claude")
	workspace := domain.Workspace{ID: "w", Path: t.TempDir()}
	run, err := (ClaudeAdapter{Command: command}).Start(context.Background(), domain.SessionSpec{
		Workspace: workspace, Provider: domain.ProviderClaude, Mode: domain.ModeStructured,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	if err := run.SendTurn(context.Background(), "run a command"); err != nil {
		t.Fatal(err)
	}
	approval := nextEvent(t, run.Events(), "approval.requested")
	if err := run.ResolveApproval(approval.ProviderRequestID, true); err != nil {
		t.Fatal(err)
	}
	delta := nextEvent(t, run.Events(), "message.delta")
	if delta.Payload.(map[string]any)["delta"] == "" {
		t.Fatal("empty Claude message delta")
	}
	nextEvent(t, run.Events(), "turn.completed")
}

func TestCodexExplicitResumeUsesSavedThread(t *testing.T) {
	command := helperCommand(t, "codex")
	run, err := (CodexAdapter{Command: command}).Start(context.Background(), domain.SessionSpec{
		Workspace: domain.Workspace{ID: "w", Path: t.TempDir()}, Provider: domain.ProviderCodex,
		Mode: domain.ModeStructured, ProviderSessionID: "saved-thread",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	event := nextEvent(t, run.Events(), "provider.session")
	if event.Payload.(map[string]any)["id"] != "thread-resumed" {
		t.Fatalf("resumed event = %#v", event.Payload)
	}
}

func TestProviderHelperProcess(t *testing.T) {
	kind := os.Getenv("PHONE_AGENT_PROVIDER_HELPER")
	if kind == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	encoder := json.NewEncoder(os.Stdout)
	switch kind {
	case "codex":
		for scanner.Scan() {
			var message rpcMessage
			if json.Unmarshal(scanner.Bytes(), &message) != nil {
				continue
			}
			switch message.Method {
			case "initialize":
				_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": message.ID, "result": map[string]any{}})
			case "thread/start":
				_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": message.ID, "result": map[string]any{
					"thread": map[string]any{"id": "thread-started"},
				}})
			case "thread/resume":
				_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": message.ID, "result": map[string]any{
					"thread": map[string]any{"id": "thread-resumed"},
				}})
			case "turn/start":
				_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": message.ID, "result": map[string]any{
					"turn": map[string]any{"id": "turn-test"},
				}})
				_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "item/agentMessage/delta", "params": map[string]any{
					"itemId": "message", "delta": "working",
				}})
				_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": 900, "method": "item/commandExecution/requestApproval", "params": map[string]any{
					"command": "echo test",
				}})
			case "":
				if rpcKey(message.ID) == "900" && message.Error == nil && len(message.Result) > 0 {
					var result struct {
						Decision string `json:"decision"`
					}
					_ = json.Unmarshal(message.Result, &result)
					if result.Decision != "accept" {
						t.Fatalf("Codex approval decision = %q", result.Decision)
					}
					_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{"status": "completed"}})
					return
				}
			}
		}
	case "claude":
		if !scanner.Scan() {
			t.Fatal("no Claude user message")
		}
		_ = encoder.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "claude-session"})
		_ = encoder.Encode(map[string]any{
			"type": "control_request", "request_id": "permission-1",
			"request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": "echo test"}},
		})
		if !scanner.Scan() {
			t.Fatal("no Claude control response")
		}
		var response struct {
			Type     string `json:"type"`
			Response struct {
				Subtype  string `json:"subtype"`
				Response struct {
					Behavior string `json:"behavior"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(scanner.Bytes(), &response) != nil || response.Type != "control_response" ||
			response.Response.Response.Behavior != "allow" {
			t.Fatalf("unexpected Claude approval response: %s", scanner.Text())
		}
		_ = encoder.Encode(map[string]any{
			"type": "stream_event",
			"event": map[string]any{
				"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": "done"},
			},
		})
		_ = encoder.Encode(map[string]any{"type": "result", "subtype": "success", "result": "done"})
	}
}
