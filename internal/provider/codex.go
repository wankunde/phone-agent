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

type CodexAdapter struct {
	Command string
}

func (a CodexAdapter) binary() string {
	if a.Command != "" {
		return a.Command
	}
	return "codex"
}
func (CodexAdapter) Kind() domain.ProviderKind { return domain.ProviderCodex }
func (CodexAdapter) Mode() domain.SessionMode  { return domain.ModeStructured }
func (a CodexAdapter) Probe(ctx context.Context) domain.Capabilities {
	return probeCommand(ctx, a.binary(), []string{"app-server", "--help"}, domain.Capabilities{
		Structured: true, Streaming: true, Interrupt: true, Approvals: true, Resume: true,
	})
}
func (a CodexAdapter) Start(ctx context.Context, spec domain.SessionSpec) (Run, error) {
	run := &codexRun{events: make(chan Event, 256), approvals: make(map[string]chan bool)}
	proc, err := startJSONProcess(ctx, a.binary(), []string{"app-server"}, spec.Workspace.Path, nil, run.handle)
	if err != nil {
		return nil, err
	}
	run.proc = proc
	if _, err := proc.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "phone-agent", "title": "Phone Agent", "version": "0.1.0"},
		"capabilities": map[string]any{"experimentalApi": false},
	}); err != nil {
		_ = proc.Close()
		return nil, err
	}
	if err := proc.write(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}}); err != nil {
		_ = proc.Close()
		return nil, err
	}
	method := "thread/start"
	params := map[string]any{"cwd": spec.Workspace.Path, "approvalPolicy": "on-request"}
	if spec.ProviderSessionID != "" {
		method = "thread/resume"
		params = map[string]any{"threadId": spec.ProviderSessionID, "cwd": spec.Workspace.Path}
	}
	result, err := proc.call(ctx, method, params)
	if err != nil {
		_ = proc.Close()
		return nil, err
	}
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(result, &started); err != nil || started.Thread.ID == "" {
		_ = proc.Close()
		return nil, fmt.Errorf("codex %s returned no thread id", method)
	}
	run.threadID = started.Thread.ID
	run.events <- Event{Type: "provider.session", Payload: map[string]any{"id": started.Thread.ID}}
	return run, nil
}

type codexRun struct {
	proc      *jsonProcess
	events    chan Event
	threadID  string
	turnID    string
	mu        sync.Mutex
	approvals map[string]chan bool
}

func (r *codexRun) Events() <-chan Event  { return r.events }
func (r *codexRun) Done() <-chan struct{} { return r.proc.closed }

func (r *codexRun) SendTurn(ctx context.Context, text string) error {
	result, err := r.proc.call(ctx, "turn/start", map[string]any{
		"threadId": r.threadID,
		"input":    []map[string]any{{"type": "text", "text": text}},
	})
	if err != nil {
		return err
	}
	var turn struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(result, &turn)
	r.mu.Lock()
	r.turnID = turn.Turn.ID
	r.mu.Unlock()
	return nil
}

func (r *codexRun) Interrupt(ctx context.Context) error {
	r.mu.Lock()
	turnID := r.turnID
	r.mu.Unlock()
	if turnID == "" {
		return nil
	}
	_, err := r.proc.call(ctx, "turn/interrupt", map[string]any{"threadId": r.threadID, "turnId": turnID})
	return err
}

func (r *codexRun) Input(context.Context, []byte) error    { return ErrUnsupported }
func (r *codexRun) Resize(context.Context, int, int) error { return ErrUnsupported }
func (r *codexRun) Close() error                           { return r.proc.Close() }
func (r *codexRun) ResolveApproval(id string, approved bool) error {
	r.mu.Lock()
	wait := r.approvals[id]
	r.mu.Unlock()
	if wait == nil {
		return fmt.Errorf("unknown approval %s", id)
	}
	select {
	case wait <- approved:
		return nil
	default:
		return fmt.Errorf("approval %s already handled", id)
	}
}

func (r *codexRun) handle(message rpcMessage) {
	if message.Method == "" {
		return
	}
	if len(message.ID) > 0 {
		go r.handleServerRequest(message)
		return
	}
	var params map[string]any
	_ = json.Unmarshal(message.Params, &params)
	switch message.Method {
	case "item/agentMessage/delta":
		r.events <- Event{Type: "message.delta", Payload: map[string]any{
			"itemId": stringValue(params, "itemId"), "delta": stringValue(params, "delta"),
		}}
	case "item/started":
		r.events <- Event{Type: "tool.started", Payload: map[string]any{"item": params["item"]}}
	case "item/completed":
		r.events <- Event{Type: "tool.completed", Payload: map[string]any{"item": params["item"]}}
	case "turn/started":
		r.events <- Event{Type: "turn.started", Payload: params}
	case "turn/completed":
		r.events <- Event{Type: "turn.completed", Payload: params}
	case "error":
		r.events <- Event{Type: "error", Payload: params}
	}
}

func (r *codexRun) handleServerRequest(message rpcMessage) {
	if !strings.Contains(strings.ToLower(message.Method), "approval") {
		_ = r.proc.replyError(message.ID, -32601, "this server request is not supported by Phone Agent")
		return
	}
	requestID := rpcKey(message.ID)
	wait := make(chan bool, 1)
	r.mu.Lock()
	r.approvals[requestID] = wait
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.approvals, requestID)
		r.mu.Unlock()
	}()
	var detail any
	_ = json.Unmarshal(message.Params, &detail)
	title := "Approve agent action"
	if strings.Contains(message.Method, "commandExecution") {
		title = "Run a command"
	} else if strings.Contains(message.Method, "fileChange") {
		title = "Apply a file change"
	} else if strings.Contains(message.Method, "permissions") {
		title = "Grant additional permissions"
	}
	r.events <- Event{Type: "approval.requested", ProviderRequestID: requestID, Payload: map[string]any{
		"title": title, "detail": detail,
	}}
	select {
	case approved := <-wait:
		if strings.Contains(message.Method, "permissions") {
			if !approved {
				_ = r.proc.reply(message.ID, map[string]any{"permissions": map[string]any{}})
				return
			}
			var params struct {
				Permissions any `json:"permissions"`
			}
			_ = json.Unmarshal(message.Params, &params)
			_ = r.proc.reply(message.ID, map[string]any{"permissions": params.Permissions, "scope": "turn"})
			return
		}
		decision := "decline"
		if approved {
			decision = "accept"
		}
		_ = r.proc.reply(message.ID, map[string]any{"decision": decision})
	case <-time.After(15 * time.Minute):
		_ = r.proc.reply(message.ID, map[string]any{"decision": "decline"})
	}
}

func stringValue(m map[string]any, key string) string {
	value, _ := m[key].(string)
	return value
}

func probeCommand(ctx context.Context, command string, args []string, extra ...any) domain.Capabilities {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, command, args...)
	if err := cmd.Run(); err != nil {
		return domain.Capabilities{UnsupportedNotes: []string{err.Error()}}
	}
	capabilities := extra[0].(domain.Capabilities)
	return capabilities
}
