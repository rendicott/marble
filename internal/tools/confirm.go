package tools

import (
	"fmt"
	"sync"
	"time"
)

// HarnessConfirm is a pending Accept/Deny card owned by the harness
// (browser_handoff and other no-peer confirms). Independent of PeerHub.
type HarnessConfirm struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id,omitempty"`
	Prompt    string    `json:"prompt"`
	Risk      string    `json:"risk,omitempty"`
	URL       string    `json:"url,omitempty"`
	Source    string    `json:"source,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Expired   bool      `json:"expired,omitempty"`
}

type pendingHarnessConfirm struct {
	HarnessConfirm
	done chan bool
}

// ConfirmStore holds harness-owned pending confirms.
type ConfirmStore struct {
	mu   sync.Mutex
	byID map[string]*pendingHarnessConfirm
}

const staleHarnessConfirmKeep = 30 * time.Minute

// NewConfirmStore constructs an empty store.
func NewConfirmStore() *ConfirmStore {
	return &ConfirmStore{byID: make(map[string]*pendingHarnessConfirm)}
}

func (r *Registry) confirmStore() *ConfirmStore {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Confirms == nil {
		r.Confirms = NewConfirmStore()
	}
	return r.Confirms
}

// Put registers a pending confirm and returns a waiter channel.
func (s *ConfirmStore) Put(p HarnessConfirm) <-chan bool {
	if s == nil {
		ch := make(chan bool, 1)
		ch <- false
		return ch
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID == nil {
		s.byID = make(map[string]*pendingHarnessConfirm)
	}
	done := make(chan bool, 1)
	cp := p
	s.byID[p.ID] = &pendingHarnessConfirm{HarnessConfirm: cp, done: done}
	return done
}

// Get returns a copy of a pending confirm or nil.
func (s *ConfirmStore) Get(id string) *HarnessConfirm {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.byID[id]
	if p == nil {
		return nil
	}
	cp := p.HarnessConfirm
	if !cp.ExpiresAt.IsZero() && time.Now().After(cp.ExpiresAt) {
		cp.Expired = true
	}
	return &cp
}

// List returns pending confirms, optionally filtered by session.
func (s *ConfirmStore) List(sessionID string) []HarnessConfirm {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := make([]HarnessConfirm, 0)
	for id, p := range s.byID {
		if p == nil {
			continue
		}
		expired := !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt)
		if expired && now.After(p.ExpiresAt.Add(staleHarnessConfirmKeep)) {
			delete(s.byID, id)
			continue
		}
		if sessionID != "" && p.SessionID != sessionID {
			continue
		}
		cp := p.HarnessConfirm
		cp.Expired = expired
		out = append(out, cp)
	}
	return out
}

// Resolve records Accept/Deny and unblocks Wait. Unknown ids error.
func (s *ConfirmStore) Resolve(id string, accept bool) error {
	if s == nil {
		return fmt.Errorf("unknown confirm id %q (already dismissed?)", id)
	}
	s.mu.Lock()
	p := s.byID[id]
	if p != nil {
		delete(s.byID, id)
	}
	s.mu.Unlock()
	if p == nil {
		return fmt.Errorf("unknown confirm id %q (already dismissed?)", id)
	}
	select {
	case p.done <- accept:
	default:
	}
	return nil
}

// Delete drops a pending confirm without signalling (timeout cleanup).
func (s *ConfirmStore) Delete(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.byID, id)
	s.mu.Unlock()
}

// ListPendingMaps is the shape ListPendingConfirms / thrash expect.
func (s *ConfirmStore) ListPendingMaps(sessionID string) []map[string]interface{} {
	list := s.List(sessionID)
	out := make([]map[string]interface{}, 0, len(list))
	for _, p := range list {
		out = append(out, map[string]interface{}{
			"id": p.ID, "session_id": p.SessionID, "computer_id": "",
			"prompt": p.Prompt, "risk": p.Risk, "url": p.URL,
			"expired": p.Expired, "source": p.Source,
		})
	}
	return out
}
