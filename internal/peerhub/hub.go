// Package peerhub manages desktop peer WebSocket connections and action RPCs (ADR-0020).
package peerhub

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// ProtocolVersion 2 adds the peer lock: a peer can be paired with several
// harnesses and only the lock holder may send actions (see lock.go).
const ProtocolVersion = 2

// Caps reported by a peer.
type Caps struct {
	Browser bool `json:"browser"`
	Desktop bool `json:"desktop"`
	Confirm bool `json:"confirm"`
	Exec    bool `json:"exec,omitempty"`
	// Lock: peer enforces the v2 lock; harness must acquire before actions.
	Lock bool `json:"lock,omitempty"`
	// Region: screenshot accepts region/space/scale/max_edge and desktop_click zoom.
	Region bool `json:"region,omitempty"`
	// A11y: peer can run ax_list_windows / ax_state / ax_click (native accessibility tree).
	A11y bool `json:"a11y,omitempty"`
}

// Envelope is a wire message (both directions).
type Envelope struct {
	Type            string                 `json:"type"`
	ProtocolVersion int                    `json:"protocol_version,omitempty"`
	ID              string                 `json:"id,omitempty"`
	DeviceID        string                 `json:"device_id,omitempty"`
	Token           string                 `json:"token,omitempty"`
	ComputerID      string                 `json:"computer_id,omitempty"`
	Kind            string                 `json:"kind,omitempty"`
	DeadlineMS      int64                  `json:"deadline_ms,omitempty"`
	Payload         json.RawMessage        `json:"payload,omitempty"`
	OK              bool                   `json:"ok,omitempty"`
	Error           string                 `json:"error,omitempty"`
	Caps            *Caps                  `json:"caps,omitempty"`
	OS              string                 `json:"os,omitempty"`
	PeerVersion     string                 `json:"peer_version,omitempty"`
	ScreenshotB64   string                 `json:"screenshot_b64,omitempty"`
	Text            string                 `json:"text,omitempty"`
	Meta            map[string]interface{} `json:"meta,omitempty"`
	// InstanceID / HarnessName are sent in hello_ack (protocol v2).
	InstanceID  string `json:"instance_id,omitempty"`
	HarnessName string `json:"harness_name,omitempty"`
}

// Conn is one online peer.
type Conn struct {
	ComputerID string
	DeviceID   string
	Caps       Caps
	OS         string
	PeerVer    string
	LastSeen   time.Time

	mu      sync.Mutex
	ws      *websocket.Conn
	pending map[string]chan Envelope
	closed  bool

	hub  *Hub
	lock connLock
}

// PendingConfirm is a high-risk peer action waiting for human Accept/Deny.
// Can be resolved from the peer mini-UI/tray OR from the Marble harness UI.
type PendingConfirm struct {
	ID         string    `json:"id"`
	SessionID  string    `json:"session_id,omitempty"`
	ComputerID string    `json:"computer_id"`
	Prompt     string    `json:"prompt"`
	Risk       string    `json:"risk,omitempty"`
	URL        string    `json:"url,omitempty"` // harness Accept/Deny page (Tailscale-reachable)
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	// Expired is set in ListConfirms copies after ExpiresAt (kept briefly so UI can dismiss).
	Expired bool `json:"expired,omitempty"`
}

// Hub tracks online peers by computer id.
type Hub struct {
	mu       sync.Mutex
	peers    map[string]*Conn // computer_id
	confirms map[string]*PendingConfirm

	// InstanceID is sent to peers in hello_ack. It changes every harness start,
	// so a peer drops a lock held by a previous (crashed) process of this harness.
	InstanceID string
	// Name labels this harness in the peer tray ("held by <Name>").
	Name string

	// lockUsers: computer_id → holder keys (session ids) using the peer lock.
	// Kept on the hub, not the Conn, because the peer keeps our lock across a
	// reconnect and we must still release it when the last user finishes.
	lockMu    sync.Mutex
	lockUsers map[string]map[string]bool
}

// NewHub creates an empty hub.
func NewHub() *Hub {
	name, _ := os.Hostname()
	return &Hub{
		peers:      make(map[string]*Conn),
		confirms:   make(map[string]*PendingConfirm),
		InstanceID: uuid.NewString(),
		Name:       name,
		lockUsers:  make(map[string]map[string]bool),
	}
}

// Register attaches a websocket for a computer.
// If another peer is already online for this computer_id, the old connection is closed
// (last writer wins). Running two marble-peer processes for the same device causes a
// reconnect fight — peer enforces a single-instance lock.
func (h *Hub) Register(computerID, deviceID string, caps Caps, os, peerVer string, ws *websocket.Conn) *Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	if old, ok := h.peers[computerID]; ok {
		log.Printf("peerhub: replacing connection computer_id=%s (old device=%s)", computerID, old.DeviceID)
		old.closeLocked()
	}
	c := &Conn{
		ComputerID: computerID,
		DeviceID:   deviceID,
		Caps:       caps,
		OS:         os,
		PeerVer:    peerVer,
		LastSeen:   time.Now(),
		ws:         ws,
		pending:    make(map[string]chan Envelope),
		hub:        h,
	}
	h.peers[computerID] = c
	log.Printf("peerhub: online computer_id=%s device=%s os=%s", computerID, deviceID, os)
	c.startKeepAlive()
	return c
}

// Unregister removes a peer if still the same conn.
func (h *Hub) Unregister(computerID string, c *Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if cur, ok := h.peers[computerID]; ok && cur == c {
		delete(h.peers, computerID)
		c.closeLocked()
		log.Printf("peerhub: offline computer_id=%s", computerID)
	}
}

// Get returns online conn or nil.
func (h *Hub) Get(computerID string) *Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.peers[computerID]
}

// ListOnline returns public status maps.
func (h *Hub) ListOnline() map[string]map[string]interface{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]map[string]interface{})
	for id, c := range h.peers {
		out[id] = map[string]interface{}{
			"online":       true,
			"os":           c.OS,
			"caps":         c.Caps,
			"last_seen":    c.LastSeen.UTC().Format(time.RFC3339),
			"peer_version": c.PeerVer,
			"lock":         c.LockStatus(),
		}
	}
	return out
}

func (c *Conn) closeLocked() {
	if c.closed {
		return
	}
	c.closed = true
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	_ = c.ws.Close()
}

// startKeepAlive sends application-level pings so the peer's read deadline
// (typically 90s) does not fire during idle periods.
func (c *Conn) startKeepAlive() {
	go func() {
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for range t.C {
			c.mu.Lock()
			if c.closed {
				c.mu.Unlock()
				return
			}
			err := c.ws.WriteJSON(Envelope{Type: "ping"})
			c.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
}

// ReadLoop processes peer messages until disconnect.
func (c *Conn) ReadLoop() {
	defer func() {
		c.mu.Lock()
		c.closeLocked()
		c.mu.Unlock()
	}()
	for {
		_, data, err := c.ws.ReadMessage()
		if err != nil {
			return
		}
		var env Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		c.LastSeen = time.Now()
		switch env.Type {
		case "result", "error":
			c.mu.Lock()
			ch := c.pending[env.ID]
			if ch != nil {
				delete(c.pending, env.ID)
				select {
				case ch <- env:
				default:
				}
			}
			c.mu.Unlock()
		case "pong", "hello_ack":
			// ignore keepalives
		case "lock_state":
			c.onLockState(env.Meta)
		case "ping":
			// peer-initiated keepalive — reply
			c.mu.Lock()
			if !c.closed {
				_ = c.ws.WriteJSON(Envelope{Type: "pong"})
			}
			c.mu.Unlock()
		default:
			// peer-initiated (confirm response etc.)
			if env.Type == "confirm_result" {
				c.mu.Lock()
				ch := c.pending[env.ID]
				if ch != nil {
					delete(c.pending, env.ID)
					select {
					case ch <- env:
					default:
					}
				}
				c.mu.Unlock()
			}
		}
	}
}

// Call sends an action and waits for result up to deadline.
func (c *Conn) Call(kind string, payload interface{}, deadline time.Duration) (Envelope, error) {
	return c.CallWithID(uuid.NewString(), kind, payload, deadline)
}

// CallWithID is Call with a caller-chosen action id (used so computer_confirm
// can share the same id with harness UI Accept/Deny).
func (c *Conn) CallWithID(id, kind string, payload interface{}, deadline time.Duration) (Envelope, error) {
	if deadline <= 0 {
		deadline = 120 * time.Second
	}
	if deadline > 5*time.Minute {
		deadline = 5 * time.Minute
	}
	if strings.TrimSpace(id) == "" {
		id = uuid.NewString()
	}
	var raw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return Envelope{}, err
		}
		raw = b
	}
	env := Envelope{
		Type:       "action",
		ID:         id,
		Kind:       kind,
		DeadlineMS: deadline.Milliseconds(),
		Payload:    raw,
	}
	return c.roundTrip(env, deadline+2*time.Second)
}

// roundTrip writes env and waits for the peer's result with the same id.
func (c *Conn) roundTrip(env Envelope, timeout time.Duration) (Envelope, error) {
	id := env.ID
	ch := make(chan Envelope, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return Envelope{}, fmt.Errorf("peer offline")
	}
	c.pending[id] = ch
	err := c.ws.WriteJSON(env)
	c.mu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return Envelope{}, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res, ok := <-ch:
		if !ok {
			return Envelope{}, fmt.Errorf("peer disconnected")
		}
		if res.Type == "error" || !res.OK && res.Error != "" {
			if res.Error == "" {
				res.Error = "peer action failed"
			}
			return res, fmt.Errorf("%s", res.Error)
		}
		return res, nil
	case <-timer.C:
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return Envelope{}, fmt.Errorf("peer action timeout")
	}
}

// PutConfirm registers a pending human confirmation (harness UI + peer mini-UI).
func (h *Hub) PutConfirm(p PendingConfirm) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.confirms == nil {
		h.confirms = make(map[string]*PendingConfirm)
	}
	cp := p
	h.confirms[p.ID] = &cp
}

// DeleteConfirm removes a pending confirmation.
func (h *Hub) DeleteConfirm(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.confirms, id)
}

// GetConfirm returns a copy of a pending confirmation or nil.
func (h *Hub) GetConfirm(id string) *PendingConfirm {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.confirms[id]
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

// staleConfirmKeep is how long expired confirms stay listable for UI dismiss.
const staleConfirmKeep = 30 * time.Minute

// ListConfirms returns pending confirms, optionally filtered by session_id.
// Expired confirms are kept for staleConfirmKeep so the harness can surface and dismiss them.
func (h *Hub) ListConfirms(sessionID string) []PendingConfirm {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	out := make([]PendingConfirm, 0)
	for id, p := range h.confirms {
		if p == nil {
			continue
		}
		expired := !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt)
		if expired && now.After(p.ExpiresAt.Add(staleConfirmKeep)) {
			delete(h.confirms, id)
			continue
		}
		if sessionID != "" && p.SessionID != sessionID {
			continue
		}
		cp := *p
		cp.Expired = expired
		out = append(out, cp)
	}
	return out
}

// ResolveConfirmFromHarness tells the peer the human accepted/denied via Marble UI.
// Always removes the pending confirm locally. If the peer is offline / already timed
// out, dismiss still succeeds so stale cards can be purged from the harness UI.
func (h *Hub) ResolveConfirmFromHarness(id string, accept bool) error {
	h.mu.Lock()
	p := h.confirms[id]
	var computerID string
	if p != nil {
		computerID = p.ComputerID
		delete(h.confirms, id)
	}
	h.mu.Unlock()
	if computerID == "" {
		return fmt.Errorf("unknown confirm id %q (already dismissed?)", id)
	}
	c := h.Get(computerID)
	if c == nil {
		// Local dismiss OK — peer already timed out or offline.
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	_ = c.ws.WriteJSON(Envelope{
		Type: "confirm_resolve",
		ID:   id,
		OK:   accept,
	})
	return nil
}

// Cancel asks peer to stop current action (best effort).
func (c *Conn) Cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	_ = c.ws.WriteJSON(Envelope{Type: "cancel"})
}
