package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"phone-agent/internal/domain"
)

type ClaudeAdapter struct {
	Command string
}

func (a ClaudeAdapter) binary() string {
	if a.Command != "" {
		return a.Command
	}
	return "claude"
}
func (ClaudeAdapter) Kind() domain.ProviderKind { return domain.ProviderClaude }
func (ClaudeAdapter) Mode() domain.SessionMode  { return domain.ModeStructured }
func (a ClaudeAdapter) Probe(ctx context.Context) domain.Capabilities {
	capabilities := probeCommand(ctx, a.binary(), []string{"--version"}, domain.Capabilities{
		Structured: true, Streaming: true, Interrupt: true, Approvals: true, Resume: true,
	})
	if len(capabilities.UnsupportedNotes) > 0 {
		return capabilities
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(checkCtx, a.binary(), "--help").CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--permission-prompts") {
		return domain.Capabilities{UnsupportedNotes: []string{"Claude CLI does not expose structured host permission prompts"}}
	}
	return capabilities
}

func (a ClaudeAdapter) Start(ctx context.Context, spec domain.SessionSpec) (Run, error) {
	run := &claudeRun{
		events: make(chan Event, 256), approvals: make(map[string]*claudeApproval),
	}
	args := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--include-partial-messages", "--replay-user-messages",
		"--permission-mode", "manual", "--permission-prompts", "host",
	}
	if spec.ProviderSessionID != "" {
		args = append(args, "--resume", spec.ProviderSessionID)
	}
	proc, err := startRawJSONProcess(ctx, a.binary(), args, spec.Workspace.Path, run.handleRaw)
	if err != nil {
		return nil, err
	}
	run.proc = proc
	return run, nil
}

type claudeApproval struct {
	decision chan bool
	input    any
}

type claudeRun struct {
	proc      *jsonProcess
	events    chan Event
	mu        sync.Mutex
	approvals map[string]*claudeApproval
}

func (r *claudeRun) Events() <-chan Event  { return r.events }
func (r *claudeRun) Done() <-chan struct{} { return r.proc.closed }

func (r *claudeRun) SendTurn(_ context.Context, text string) error {
	return r.proc.write(map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user", "content": []map[string]any{{"type": "text", "text": text}},
		},
	})
}

func (r *claudeRun) Interrupt(ctx context.Context) error {
	return r.proc.write(map[string]any{
		"type": "control_request", "request_id": "interrupt-" + fmt.Sprint(time.Now().UnixNano()),
		"request": map[string]any{"subtype": "interrupt"},
	})
}

func (r *claudeRun) Input(context.Context, []byte) error    { return ErrUnsupported }
func (r *claudeRun) Resize(context.Context, int, int) error { return ErrUnsupported }
func (r *claudeRun) Close() error                           { return r.proc.Close() }

func (r *claudeRun) ResolveApproval(id string, approved bool) error {
	r.mu.Lock()
	approval := r.approvals[id]
	r.mu.Unlock()
	if approval == nil {
		return fmt.Errorf("unknown approval %s", id)
	}
	select {
	case approval.decision <- approved:
		return nil
	default:
		return fmt.Errorf("approval %s already handled", id)
	}
}

func (r *claudeRun) handleRaw(line []byte) {
	var message map[string]any
	if json.Unmarshal(line, &message) != nil {
		return
	}
	switch stringValue(message, "type") {
	case "system":
		if stringValue(message, "subtype") == "init" {
			if sessionID := stringValue(message, "session_id"); sessionID != "" {
				r.events <- Event{Type: "provider.session", Payload: map[string]any{"id": sessionID}}
			}
		}
	case "stream_event":
		event, _ := message["event"].(map[string]any)
		if stringValue(event, "type") == "content_block_delta" {
			delta, _ := event["delta"].(map[string]any)
			if stringValue(delta, "type") == "text_delta" {
				r.events <- Event{Type: "message.delta", Payload: map[string]any{
					"itemId": "claude-assistant", "delta": stringValue(delta, "text"),
				}}
			}
		}
	case "assistant":
		msg, _ := message["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, raw := range content {
			block, _ := raw.(map[string]any)
			if stringValue(block, "type") == "tool_use" {
				r.events <- Event{Type: "tool.started", Payload: map[string]any{
					"itemId": stringValue(block, "id"), "name": stringValue(block, "name"), "input": block["input"],
				}}
			}
		}
	case "user":
		msg, _ := message["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, raw := range content {
			block, _ := raw.(map[string]any)
			if stringValue(block, "type") == "tool_result" {
				r.events <- Event{Type: "tool.completed", Payload: map[string]any{
					"itemId": stringValue(block, "tool_use_id"), "isError": block["is_error"],
				}}
			}
		}
	case "result":
		r.events <- Event{Type: "turn.completed", Payload: map[string]any{
			"status": stringValue(message, "subtype"), "result": message["result"],
		}}
	case "control_request":
		go r.handlePermission(message)
	}
}

func (r *claudeRun) handlePermission(message map[string]any) {
	requestID := stringValue(message, "request_id")
	request, _ := message["request"].(map[string]any)
	if requestID == "" || stringValue(request, "subtype") != "can_use_tool" {
		return
	}
	approval := &claudeApproval{decision: make(chan bool, 1), input: request["input"]}
	r.mu.Lock()
	r.approvals[requestID] = approval
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.approvals, requestID)
		r.mu.Unlock()
	}()
	r.events <- Event{Type: "approval.requested", ProviderRequestID: requestID, Payload: map[string]any{
		"title":  "Allow " + stringValue(request, "tool_name"),
		"detail": map[string]any{"tool": stringValue(request, "tool_name"), "input": request["input"]},
	}}
	approved := false
	select {
	case approved = <-approval.decision:
	case <-time.After(15 * time.Minute):
	}
	response := map[string]any{"behavior": "deny", "message": "Denied from Phone Agent"}
	if approved {
		response = map[string]any{"behavior": "allow", "updatedInput": approval.input}
	}
	_ = r.proc.write(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype": "success", "request_id": requestID, "response": response,
		},
	})
}
