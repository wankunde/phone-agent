package provider

import (
	"context"
	"strings"
	"sync"
	"time"

	"phone-agent/internal/domain"
)

type MockAdapter struct{}

func (MockAdapter) Kind() domain.ProviderKind { return domain.ProviderMock }
func (MockAdapter) Mode() domain.SessionMode  { return domain.ModeStructured }
func (MockAdapter) Probe(context.Context) domain.Capabilities {
	return domain.Capabilities{Structured: true, Streaming: true, Interrupt: true, Approvals: true}
}
func (MockAdapter) Start(context.Context, domain.SessionSpec) (Run, error) {
	return &mockRun{
		events: make(chan Event, 32), approvals: make(map[string]chan bool), done: make(chan struct{}),
	}, nil
}

type mockRun struct {
	events    chan Event
	mu        sync.Mutex
	approvals map[string]chan bool
	done      chan struct{}
	closed    bool
}

func (r *mockRun) Events() <-chan Event  { return r.events }
func (r *mockRun) Done() <-chan struct{} { return r.done }

func (r *mockRun) SendTurn(ctx context.Context, text string) error {
	r.mu.Lock()
	requestID := ""
	if strings.Contains(strings.ToLower(text), "approve") {
		requestID = "mock-approval"
		wait := make(chan bool, 1)
		r.approvals[requestID] = wait
		r.mu.Unlock()
		r.emit(Event{Type: "approval.requested", ProviderRequestID: requestID, Payload: map[string]any{
			"title": "Run a command", "detail": map[string]any{"command": "echo mock-action", "cwd": "/workspace"},
		}})
		go func() {
			defer func() {
				r.mu.Lock()
				delete(r.approvals, requestID)
				r.mu.Unlock()
			}()
			select {
			case approved := <-wait:
				if !approved {
					r.emit(Event{Type: "message.delta", Payload: map[string]any{"itemId": "assistant", "delta": "The requested action was denied."}})
					r.emit(Event{Type: "turn.completed", Payload: map[string]any{"status": "completed"}})
					return
				}
			case <-r.done:
				return
			}
			r.emit(Event{Type: "message.delta", Payload: map[string]any{"itemId": "assistant", "delta": "The action was approved and completed."}})
			r.emit(Event{Type: "turn.completed", Payload: map[string]any{"status": "completed"}})
		}()
		return nil
	} else {
		r.mu.Unlock()
	}
	go func() {
		parts := strings.Fields(text)
		reply := "Mock agent received your message."
		if len(parts) > 0 {
			reply += " You said: " + strings.Join(parts, " ")
		}
		for _, chunk := range splitText(reply, 12) {
			select {
			case <-r.done:
				return
			case <-time.After(15 * time.Millisecond):
			}
			r.emit(Event{Type: "message.delta", Payload: map[string]any{"itemId": "assistant", "delta": chunk}})
		}
		r.emit(Event{Type: "turn.completed", Payload: map[string]any{"status": "completed"}})
	}()
	return nil
}

func (r *mockRun) emit(event Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.events <- event
}

func splitText(value string, size int) []string {
	runes := []rune(value)
	var out []string
	for len(runes) > size {
		out = append(out, string(runes[:size]))
		runes = runes[size:]
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}

func (r *mockRun) Interrupt(context.Context) error {
	r.emit(Event{Type: "turn.completed", Payload: map[string]any{"status": "interrupted"}})
	return nil
}
func (r *mockRun) Input(context.Context, []byte) error    { return ErrUnsupported }
func (r *mockRun) Resize(context.Context, int, int) error { return ErrUnsupported }
func (r *mockRun) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.closed = true
		close(r.done)
		close(r.events)
	}
	return nil
}
func (r *mockRun) ResolveApproval(id string, ok bool) error {
	r.mu.Lock()
	wait := r.approvals[id]
	r.mu.Unlock()
	if wait == nil {
		return ErrUnsupported
	}
	select {
	case wait <- ok:
		return nil
	default:
		return ErrUnsupported
	}
}
