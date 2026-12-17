package provider

import (
	"context"

	"phone-agent/internal/domain"
)

type Event struct {
	Type              string
	Payload           any
	ProviderRequestID string
}

type Sink interface {
	Emit(Event)
}

type Run interface {
	Events() <-chan Event
	Done() <-chan struct{}
	SendTurn(ctx context.Context, text string) error
	Interrupt(ctx context.Context) error
	Input(ctx context.Context, data []byte) error
	Resize(ctx context.Context, cols, rows int) error
	ResolveApproval(requestID string, approved bool) error
	Close() error
}

type Adapter interface {
	Kind() domain.ProviderKind
	Mode() domain.SessionMode
	Probe(ctx context.Context) domain.Capabilities
	Start(ctx context.Context, spec domain.SessionSpec) (Run, error)
}

type Registry struct {
	structured map[domain.ProviderKind]Adapter
	pty        Adapter
}

func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{structured: make(map[domain.ProviderKind]Adapter)}
	for _, adapter := range adapters {
		if adapter.Mode() == domain.ModePTY {
			r.pty = adapter
		} else {
			r.structured[adapter.Kind()] = adapter
		}
	}
	return r
}

func (r *Registry) Adapter(kind domain.ProviderKind, mode domain.SessionMode) (Adapter, domain.Capabilities, error) {
	var adapter Adapter
	if mode == domain.ModePTY {
		adapter = r.pty
	} else {
		adapter = r.structured[kind]
	}
	if adapter == nil {
		return nil, domain.Capabilities{}, ErrUnsupported
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	return adapter, adapter.Probe(ctx), nil
}

var ErrUnsupported = unsupportedError{}

type unsupportedError struct{}

func (unsupportedError) Error() string { return "provider mode is not supported" }
