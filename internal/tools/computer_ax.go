package tools

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rendicott/marble/internal/peerhub"
)

// axTreeCap is the model-visible tree budget. AX dumps can be huge and this
// repo's sinks mirror assistant text that quotes tool results.
const axTreeCap = 40000

const axCapMissing = "this peer does not advertise a11y (caps.a11y) — run `marble-peer install-deps` on the peer"

type axArgs struct {
	ComputerID   string      `json:"computer_id"`
	Action       string      `json:"action"`
	PID          json.Number `json:"pid"`
	WindowID     json.Number `json:"window_id"`
	Query        string      `json:"query"`
	Screenshot   bool        `json:"screenshot"`
	Session      string      `json:"session"`
	ElementToken string      `json:"element_token"`
	X            *int        `json:"x"`
	Y            *int        `json:"y"`
	CaptureID    string      `json:"capture_id"`
}

func (r *Registry) computerAX(argsJSON string, tc *TurnContext) (string, error) {
	var args axArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	switch action {
	case "list", "state", "click":
	default:
		return "", fmt.Errorf("unknown action %q (list|state|click)", args.Action)
	}
	if action != "list" {
		if _, err := axInt(args.PID, "pid"); err != nil {
			return "", err
		}
		if _, err := axInt(args.WindowID, "window_id"); err != nil {
			return "", err
		}
	}
	if action == "click" {
		token := strings.TrimSpace(args.ElementToken)
		if token == "" && (args.X == nil || args.Y == nil) {
			return "", fmt.Errorf("click requires element_token or x,y (and capture_id from the matching state)")
		}
	}

	caps, _ := r.peerCaps(tc, args.ComputerID)
	if !caps.A11y {
		return "", fmt.Errorf("%s", axCapMissing)
	}

	switch action {
	case "list":
		return r.computerAXList(args, tc)
	case "state":
		return r.computerAXState(args, tc)
	default:
		return r.computerAXClick(args, tc)
	}
}

func axInt(n json.Number, name string) (int64, error) {
	s := strings.TrimSpace(n.String())
	if s == "" {
		return 0, fmt.Errorf("%s is required", name)
	}
	v, err := n.Int64()
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return v, nil
}

func (r *Registry) computerAXList(args axArgs, tc *TurnContext) (string, error) {
	res, err := r.peerCall(tc, args.ComputerID, "ax_list_windows", map[string]interface{}{}, 120*time.Second)
	if err != nil {
		return "", err
	}
	r.notePeerAction(tc, "ax_list_windows")
	if text := strings.TrimSpace(res.Text); text != "" {
		var v interface{}
		if json.Unmarshal([]byte(text), &v) == nil {
			b, _ := json.Marshal(v)
			return string(b), nil
		}
		return text, nil
	}
	if res.Meta != nil {
		b, _ := json.Marshal(res.Meta)
		return string(b), nil
	}
	b, _ := json.Marshal(map[string]interface{}{"ok": res.OK})
	return string(b), nil
}

func (r *Registry) computerAXState(args axArgs, tc *TurnContext) (string, error) {
	pid, _ := axInt(args.PID, "pid")
	wid, _ := axInt(args.WindowID, "window_id")
	payload := map[string]interface{}{
		"pid":       pid,
		"window_id": wid,
	}
	if q := strings.TrimSpace(args.Query); q != "" {
		payload["query"] = q
	}
	if args.Screenshot {
		payload["include_screenshot"] = true
	}
	res, err := r.peerCall(tc, args.ComputerID, "ax_state", payload, 120*time.Second)
	if err != nil {
		return "", err
	}
	tree, truncated := capAXTree(res.Text)
	out := map[string]interface{}{
		"ok":   res.OK,
		"tree": tree,
	}
	if truncated {
		out["truncated"] = true
		out["truncation_note"] = fmt.Sprintf("tree truncated to %d chars; pass query to narrow, or click from the visible tokens", axTreeCap)
	}
	copyAXMeta(out, res.Meta)
	if args.Screenshot {
		r.stageAXScreenshot(tc, res, out)
	}
	r.notePeerAction(tc, fmt.Sprintf("ax_state pid=%d window_id=%d", pid, wid))
	b, _ := json.Marshal(out)
	return string(b), nil
}

func (r *Registry) computerAXClick(args axArgs, tc *TurnContext) (string, error) {
	pid, _ := axInt(args.PID, "pid")
	wid, _ := axInt(args.WindowID, "window_id")
	payload := map[string]interface{}{
		"pid":       pid,
		"window_id": wid,
	}
	if s := strings.TrimSpace(args.Session); s != "" {
		payload["session"] = s
	}
	if token := strings.TrimSpace(args.ElementToken); token != "" {
		payload["element_token"] = token
	} else {
		payload["x"] = *args.X
		payload["y"] = *args.Y
		if id := strings.TrimSpace(args.CaptureID); id != "" {
			payload["capture_id"] = id
		}
	}
	res, err := r.peerCall(tc, args.ComputerID, "ax_click", payload, 120*time.Second)
	if err != nil {
		return "", err
	}
	out := map[string]interface{}{"ok": res.OK}
	if res.Text != "" {
		out["text"] = res.Text
	}
	copyAXMeta(out, res.Meta)
	r.notePeerAction(tc, "ax_click")
	b, _ := json.Marshal(out)
	return string(b), nil
}

func copyAXMeta(out map[string]interface{}, meta map[string]interface{}) {
	if meta == nil {
		return
	}
	for _, k := range []string{
		"snapshot_id", "capture_id", "total_element_count",
		"effect", "route", "status", "verified", "session",
	} {
		if v, ok := meta[k]; ok {
			out[k] = v
		}
	}
}

func capAXTree(s string) (string, bool) {
	if utf8.RuneCountInString(s) <= axTreeCap {
		return s, false
	}
	n := 0
	for i := range s {
		if n == axTreeCap {
			return s[:i], true
		}
		n++
	}
	return s, false
}

func (r *Registry) stageAXScreenshot(tc *TurnContext, res peerhub.Envelope, out map[string]interface{}) {
	if res.ScreenshotB64 == "" {
		out["screenshot_note"] = "screenshot requested but peer returned no image"
		return
	}
	raw, decErr := base64.StdEncoding.DecodeString(res.ScreenshotB64)
	if decErr == nil && tc != nil {
		id, mime, kind, hash, stErr := r.stagePeerScreenshot(tc, raw, "ax-window.png")
		if stErr == nil {
			out["attachment_id"] = id
			out["mime"] = mime
			out["kind"] = kind
			out["sha256"] = hash
			out["note"] = "window screenshot stored as chat attachment"
			return
		}
	}
	out["screenshot_b64_len"] = len(res.ScreenshotB64)
	out["note"] = "screenshot captured (base64 length only; staging unavailable)"
}
