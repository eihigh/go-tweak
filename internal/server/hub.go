package server

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"example.com/tweak/protocol"
)

// Session is one connected client (one process, or one browser tab).
// Sessions are cheap and disposable: every reload creates a new one, and
// each carries its own buildTime so old tabs resolve against their own
// baseline or stay unbound — they can never corrupt newer sessions.
type Session struct {
	ID        string
	BuildTime time.Time // zero = unknown (assume-fresh mode)
	Events    chan protocol.Event
	created   time.Time
	attached  bool
}

type Hub struct {
	mu       sync.Mutex
	sessions map[string]*Session
}

func NewHub() *Hub { return &Hub{sessions: map[string]*Session{}} }

func (h *Hub) NewSession(buildTime time.Time) *Session {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	s := &Session{
		ID:        hex.EncodeToString(b),
		BuildTime: buildTime,
		Events:    make(chan protocol.Event, 256),
		created:   time.Now(),
	}
	h.mu.Lock()
	h.sessions[s.ID] = s
	h.mu.Unlock()
	return s
}

func (h *Hub) Get(id string) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[id]
}

func (h *Hub) Attach(id string) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.sessions[id]
	if s != nil {
		s.attached = true
	}
	return s
}

func (h *Hub) Remove(id string) {
	h.mu.Lock()
	delete(h.sessions, id)
	h.mu.Unlock()
}

// Broadcast fans an event out to every session, dropping for slow
// consumers rather than blocking the analysis pipeline.
func (h *Hub) Broadcast(ev protocol.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sessions {
		select {
		case s.Events <- ev:
		default:
		}
	}
}

// GC drops sessions that said hello but never attached an event stream.
func (h *Hub) GC(maxIdle time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, s := range h.sessions {
		if !s.attached && time.Since(s.created) > maxIdle {
			delete(h.sessions, id)
		}
	}
}

func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions)
}
