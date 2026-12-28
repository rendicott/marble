package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Driver is the shared Ensure/Tabs/Open/Snapshot/Act vocabulary (ADR-0044 §3).
// Local Chrome is the first implementation. Peer tools keep PeerHub transport
// and reuse the action names, snapshot scrubbing, and wall detectors.
type Driver interface {
	Ensure(ctx context.Context, sessionID, profile string, force bool) (EnsureResult, error)
	Tabs(ctx context.Context) ([]Tab, error)
	Open(ctx context.Context, rawURL string, newTab bool) (string, error)
	Snapshot(ctx context.Context) (string, error)
	Act(ctx context.Context, action, target, text string, x, y int) (string, error)
}

var _ Driver = (*Manager)(nil)

// ActRequest is the shared browser_act / computer_browser_act argument shape.
type ActRequest struct {
	Action string `json:"action"`
	Target string `json:"target"`
	Text   string `json:"text"`
	Mode   string `json:"mode"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
}

// PeerActActions is the peer vocabulary: local ActActions plus Gmail helpers.
var PeerActActions = []string{
	"open_gmail", "search_gmail",
	"click_button", "click_text", "open", "click", "type", "press", "eval", "wait", "set_input_files",
}

// ParseActRequest unmarshals act args and normalizes action to lowercase.
func ParseActRequest(argsJSON string) (ActRequest, error) {
	var req ActRequest
	argsJSON = strings.TrimSpace(argsJSON)
	if argsJSON == "" || argsJSON == "null" {
		return req, fmt.Errorf("action required")
	}
	if err := json.Unmarshal([]byte(argsJSON), &req); err != nil {
		return req, err
	}
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	if req.Action == "" {
		return req, fmt.Errorf("action required")
	}
	return req, nil
}

// ValidPeerActAction reports whether action is in the peer vocabulary.
func ValidPeerActAction(action string) bool {
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "open_gmail" || action == "search_gmail" {
		return true
	}
	return ValidActAction(action)
}

// CheckPeerActAction validates a peer computer_browser_act action name.
func CheckPeerActAction(action string) error {
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "" {
		return fmt.Errorf("action required")
	}
	if !ValidPeerActAction(action) {
		return fmt.Errorf("unknown browser action %q (open_gmail|search_gmail|click_button|click_text|open|click|type|press|eval|wait|set_input_files)", action)
	}
	return nil
}
