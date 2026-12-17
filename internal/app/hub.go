package app

import (
	"sync"

	"phone-agent/internal/domain"
)

type Hub struct {
	mu      sync.Mutex
	clients map[string]map[chan domain.SessionEvent]struct{}
}

func NewHub() *Hub {
	return &Hub{clients: make(map[string]map[chan domain.SessionEvent]struct{})}
}

func (h *Hub) Subscribe(sessionID string, buffer int) (<-chan domain.SessionEvent, func()) {
	channel := make(chan domain.SessionEvent, buffer)
	h.mu.Lock()
	if h.clients[sessionID] == nil {
		h.clients[sessionID] = make(map[chan domain.SessionEvent]struct{})
	}
	h.clients[sessionID][channel] = struct{}{}
	h.mu.Unlock()
	return channel, func() {
		h.mu.Lock()
		if clients := h.clients[sessionID]; clients != nil {
			delete(clients, channel)
			if len(clients) == 0 {
				delete(h.clients, sessionID)
			}
		}
		h.mu.Unlock()
	}
}

func (h *Hub) Publish(sessionID string, event domain.SessionEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for channel := range h.clients[sessionID] {
		select {
		case channel <- event:
		default:
			delete(h.clients[sessionID], channel)
			close(channel)
		}
	}
	if len(h.clients[sessionID]) == 0 {
		delete(h.clients, sessionID)
	}
}
