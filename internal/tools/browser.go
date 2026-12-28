package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rendicott/marble/internal/browser"
)

var cookieHeaderNameRE = regexp.MustCompile(`(?i)(?:set-)?cookie\s*:`)

func (r *Registry) browserReady() error {
	if r == nil || r.Browser == nil {
		return fmt.Errorf("browser not configured")
	}
	if !r.Browser.Enabled() {
		return fmt.Errorf("browser disabled — enable via $MEMORY/browser.json (\"enabled\": true) or clear --browser-disable")
	}
	return nil
}

// browserDriver is the shared Ensure/Tabs/Open/Snapshot/Act surface.
func (r *Registry) browserDriver() browser.Driver {
	if r == nil || r.Browser == nil {
		return nil
	}
	return r.Browser
}

func (r *Registry) browserCtx(tc *TurnContext) (context.Context, context.CancelFunc) {
	parent := context.Background()
	if tc != nil && tc.Ctx != nil {
		parent = tc.Ctx
	}
	if tc != nil {
		parent = browser.ContextWithSession(parent, tc.SessionID)
	}
	return context.WithTimeout(parent, 90*time.Second)
}

func withOptionalTab(ctx context.Context, tab string) context.Context {
	tab = strings.TrimSpace(tab)
	if tab == "" {
		return ctx
	}
	return browser.ContextWithTab(ctx, tab)
}

func (r *Registry) browserEnsure(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	var args struct {
		Force   bool   `json:"force"`
		Profile string `json:"profile"`
	}
	_ = parseArgs(argsJSON, &args)
	ctx, cancel := r.browserCtx(tc)
	defer cancel()
	sid := ""
	if tc != nil {
		sid = tc.SessionID
	}
	profile := strings.TrimSpace(args.Profile)
	if profile == "" {
		profile = r.sessionBrowserProfile(sid)
	}
	drv := r.browserDriver()
	if drv == nil {
		return "", fmt.Errorf("browser not configured")
	}
	res, err := drv.Ensure(ctx, sid, profile, args.Force)
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	return string(b), nil
}

func (r *Registry) browserTabs(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	var args struct {
		Activate string `json:"activate"`
	}
	_ = parseArgs(argsJSON, &args)
	ctx, cancel := r.browserCtx(tc)
	defer cancel()
	drv := r.browserDriver()
	if drv == nil {
		return "", fmt.Errorf("browser not configured")
	}
	if activate := strings.TrimSpace(args.Activate); activate != "" {
		if r.Browser == nil {
			return "", fmt.Errorf("browser not configured")
		}
		if err := r.Browser.ActivateTab(ctx, activate); err != nil {
			return "", err
		}
	}
	tabs, err := drv.Tabs(ctx)
	if err != nil {
		return "", err
	}
	type row struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	rows := make([]row, 0, len(tabs))
	for _, t := range tabs {
		rows = append(rows, row{ID: t.ID, Title: t.Title, URL: t.URL})
	}
	b, _ := json.MarshalIndent(rows, "", "  ")
	return string(b), nil
}

func (r *Registry) browserOpen(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	var args struct {
		URL    string `json:"url"`
		NewTab bool   `json:"new_tab"`
		Tab    string `json:"tab"`
	}
	if err := parseArgs(argsJSON, &args); err != nil {
		return "", err
	}
	ctx, cancel := r.browserCtx(tc)
	defer cancel()
	ctx = withOptionalTab(ctx, args.Tab)
	if r.Browser == nil {
		return "", fmt.Errorf("browser not configured")
	}
	opened, tabID, err := r.Browser.OpenTab(ctx, args.URL, args.NewTab)
	if err != nil {
		return "", steerLocalBrowser(err)
	}
	out := "opened " + opened
	if args.NewTab && tabID != "" {
		out += " tab=" + tabID
	}
	return r.annotateAuthWall(ctx, out), nil
}

func (r *Registry) browserSnapshot(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	var args struct {
		AttachScreenshot bool   `json:"attach_screenshot"`
		Tab              string `json:"tab"`
	}
	_ = parseArgs(argsJSON, &args)
	ctx, cancel := r.browserCtx(tc)
	defer cancel()
	ctx = withOptionalTab(ctx, args.Tab)
	drv := r.browserDriver()
	if drv == nil {
		return "", fmt.Errorf("browser not configured")
	}
	text, err := drv.Snapshot(ctx)
	if err != nil {
		return "", steerLocalBrowser(err)
	}
	if strings.Contains(text, "snapshot error") || strings.Contains(text, "cdp timeout") ||
		strings.Contains(text, "akam-sw") || strings.Contains(text, "bot_wall") {
		text += "\n// NEXT: stop CDP retries; browser_snapshot again or report. Do not use computer_screenshot for the local browser."
	}
	text = r.annotateAuthWall(ctx, text)
	if !args.AttachScreenshot {
		return text, nil
	}
	return r.attachBrowserScreenshot(ctx, tc, text)
}

func (r *Registry) attachBrowserScreenshot(ctx context.Context, tc *TurnContext, text string) (string, error) {
	if r.Browser == nil {
		return "", fmt.Errorf("browser not configured")
	}
	png, w, h, err := r.Browser.CaptureScreenshot(ctx)
	if err != nil {
		return "", steerLocalBrowser(err)
	}
	if r.StageChatAttachment == nil || tc == nil || strings.TrimSpace(tc.SessionID) == "" {
		return "", fmt.Errorf("screenshot staging unavailable")
	}
	name := "browser-snapshot.png"
	id, mime, kind, err := r.StageChatAttachment(tc.SessionID, name, png, "")
	if err != nil {
		return "", err
	}
	if tc.OnChatAttachment != nil {
		tc.OnChatAttachment(Attachment{
			Path: id, Name: name, Inline: true, Mime: mime, Size: int64(len(png)),
		})
	}
	out := map[string]interface{}{
		"snapshot":      jsonSafeBrowserSnapshot(text),
		"attachment_id": id,
		"screenshot":    map[string]interface{}{"w": w, "h": h},
		"mime":          mime,
		"kind":          kind,
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}

// jsonSafeBrowserSnapshot keeps cookie/storage redaction, then strips header
// names that the line-oriented ScrubResult would otherwise match inside a
// marshaled JSON object (JSON encodes snapshot newlines as \n, so one match
// would consume the rest of the result).
func jsonSafeBrowserSnapshot(s string) string {
	s = browser.ScrubResult(s)
	return cookieHeaderNameRE.ReplaceAllString(s, "[redacted:cookie]")
}

func (r *Registry) browserAct(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	args, err := browser.ParseActRequest(argsJSON)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(strings.TrimSpace(args.Action), "set_input_files") {
		resolved, err := r.resolveBrowserFiles(args.Text, args.Target)
		if err != nil {
			return "", err
		}
		args.Text = resolved
	}
	ctx, cancel := r.browserCtx(tc)
	defer cancel()
	var tabArg struct {
		Tab string `json:"tab"`
	}
	_ = parseArgs(argsJSON, &tabArg)
	ctx = withOptionalTab(ctx, tabArg.Tab)
	drv := r.browserDriver()
	if drv == nil {
		return "", fmt.Errorf("browser not configured")
	}
	var out string
	if r.Browser != nil {
		out, err = r.Browser.ActMode(ctx, args.Action, args.Target, args.Text, args.Mode, args.X, args.Y)
	} else {
		out, err = drv.Act(ctx, args.Action, args.Target, args.Text, args.X, args.Y)
	}
	if err != nil {
		return "", steerLocalBrowser(err)
	}
	return r.annotateAuthWall(ctx, out), nil
}

func (r *Registry) resolveBrowserFiles(text, target string) (string, error) {
	raw := text
	if strings.TrimSpace(raw) == "" {
		raw = target
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ';' })
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(strings.Trim(p, `"'`))
		if p == "" {
			continue
		}
		abs, err := r.resolve(p)
		if err != nil {
			// allow absolute paths that resolve() accepts; otherwise try Abs under workspace
			if filepath.IsAbs(p) {
				return "", err
			}
			return "", err
		}
		out = append(out, abs)
	}
	if len(out) == 0 {
		return "", fmt.Errorf("set_input_files needs absolute workspace paths")
	}
	return strings.Join(out, ","), nil
}

func steerLocalBrowser(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "cdp timeout") || strings.Contains(msg, "not_found") ||
		strings.Contains(msg, "bot_wall") || strings.Contains(msg, "auth_wall") ||
		strings.Contains(msg, "snapshot error") || strings.Contains(msg, "ambiguous") {
		msg += " — NEXT: browser_snapshot (do not keep retrying CDP); do not use computer_screenshot for the local browser"
		if strings.Contains(msg, "auth_wall") {
			msg += "; call browser_handoff for a Google/human login step"
		}
	}
	return fmt.Errorf("%s", msg)
}

func (r *Registry) sessionBrowserProfile(sessionID string) string {
	if r == nil || r.GetSessionBrowserProfile == nil || sessionID == "" {
		return ""
	}
	p, err := r.GetSessionBrowserProfile(sessionID)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(p)
}

func (r *Registry) annotateAuthWall(ctx context.Context, text string) string {
	if r == nil || r.Browser == nil {
		return text
	}
	if browser.IsBotWall(text) {
		return text
	}
	pageURL := r.Browser.ActivePageURL(ctx)
	if pageURL == "" {
		pageURL = r.Browser.LastURL()
	}
	if browser.IsAuthWall(pageURL, text) {
		if !strings.Contains(text, "auth_wall") {
			text += "\n// WARNING: " + browser.AuthWallHint
		}
	}
	return text
}

func (r *Registry) browserProfile(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	var args struct {
		Action  string `json:"action"`
		Profile string `json:"profile"`
	}
	if err := parseArgs(argsJSON, &args); err != nil {
		return "", err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	switch action {
	case "list":
		b, _ := json.MarshalIndent(r.Browser.ListProfiles(), "", "  ")
		return string(b), nil
	case "status":
		ctx, cancel := r.browserCtx(tc)
		defer cancel()
		name := strings.TrimSpace(args.Profile)
		if name == "" && tc != nil {
			name = r.sessionBrowserProfile(tc.SessionID)
		}
		st, err := r.Browser.StatusProfile(ctx, name)
		if err != nil {
			return "", err
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		return string(b), nil
	case "select":
		name := strings.TrimSpace(args.Profile)
		if name == "" {
			return "", fmt.Errorf("profile name required")
		}
		if !r.Browser.HasProfile(name) {
			return "", fmt.Errorf("unknown browser profile %q (configured names only)", name)
		}
		sid := ""
		if tc != nil {
			sid = tc.SessionID
		}
		if r.SetSessionBrowserProfile != nil && sid != "" {
			if err := r.SetSessionBrowserProfile(sid, name); err != nil {
				return "", err
			}
		}
		b, _ := json.Marshal(map[string]interface{}{"ok": true, "profile": name, "session_id": sid})
		return string(b), nil
	default:
		return "", fmt.Errorf("action must be list|status|select")
	}
}

const defaultHandoffTimeout = 10 * time.Minute

func (r *Registry) handoffTimeout() time.Duration {
	if r != nil && r.HandoffTimeout > 0 {
		return r.HandoffTimeout
	}
	return defaultHandoffTimeout
}

func (r *Registry) browserHandoff(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	var args struct {
		Prompt string `json:"prompt"`
		Reason string `json:"reason"`
	}
	_ = parseArgs(argsJSON, &args)
	if strings.TrimSpace(args.Prompt) == "" {
		return "", fmt.Errorf("prompt required")
	}

	sid := ""
	if tc != nil {
		sid = tc.SessionID
	}
	profile := r.sessionBrowserProfile(sid)
	if profile == "" {
		profile = r.Browser.CurrentProfile()
	}
	if profile == "" {
		profile = r.Browser.Config.DefaultProfile
	}

	parent := context.Background()
	if tc != nil && tc.Ctx != nil {
		parent = tc.Ctx
	}
	timeout := r.handoffTimeout()
	if sid != "" {
		parent = browser.ContextWithSession(parent, sid)
	}
	ctx, cancel := context.WithTimeout(parent, timeout+30*time.Second)
	defer cancel()

	if _, err := r.Browser.EnsureHeadful(ctx, sid, profile); err != nil {
		return "", err
	}
	pageURL := r.Browser.ActivePageURL(ctx)
	if pageURL == "" {
		pageURL = r.Browser.LastURL()
	}

	confirmID := uuid.NewString()
	expires := time.Now().Add(timeout)
	harnessURL := ""
	if r.PublicBaseURL != nil {
		if base := strings.TrimRight(strings.TrimSpace(r.PublicBaseURL()), "/"); base != "" {
			harnessURL = base + "/confirm/" + confirmID
		}
	}
	prompt := strings.TrimSpace(args.Prompt)
	if profile != "" || pageURL != "" {
		prompt = fmt.Sprintf("Browser login handoff\nprofile: %s\nurl: %s\n\n%s", profile, pageURL, prompt)
	}
	store := r.confirmStore()
	wait := store.Put(HarnessConfirm{
		ID:        confirmID,
		SessionID: sid,
		Prompt:    prompt,
		Risk:      "auth",
		URL:       harnessURL,
		Source:    "browser_handoff",
		CreatedAt: time.Now(),
		ExpiresAt: expires,
	})
	if tc != nil && tc.OnPeerConfirm != nil {
		tc.OnPeerConfirm(map[string]interface{}{
			"id":         confirmID,
			"session_id": sid,
			"prompt":     prompt,
			"risk":       "auth",
			"url":        harnessURL,
			"expires_at": expires.UTC().Format(time.RFC3339),
			"source":     "browser_handoff",
		})
	}

	accepted := false
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case accepted = <-wait:
	case <-timer.C:
		accepted = false
	case <-ctx.Done():
		accepted = false
	}

	out := map[string]interface{}{
		"accepted":   accepted,
		"ok":         accepted,
		"confirm_id": confirmID,
		"profile":    profile,
		"url":        pageURL,
		"risk":       "auth",
	}
	if harnessURL != "" {
		out["confirm_url"] = harnessURL
	}
	if !accepted {
		out["hint"] = "Denied or timed out (10 minute default deny). The auth wall is unchanged — stop and wait for the operator."
		b, _ := json.Marshal(out)
		return string(b), nil
	}

	drv := r.browserDriver()
	var snap string
	var snapErr error
	if drv == nil {
		snapErr = fmt.Errorf("browser not configured")
	} else {
		snap, snapErr = drv.Snapshot(ctx)
	}
	wallGone := snapErr == nil && !browser.IsAuthWall(r.Browser.ActivePageURL(ctx), snap)
	out["wall_gone"] = wallGone
	if snap != "" {
		out["snapshot"] = snap
	}
	if snapErr != nil {
		out["snapshot_error"] = snapErr.Error()
	}
	if !wallGone {
		out["hint"] = "Accepted, but the snapshot still looks like an auth wall. Snapshot again or call browser_handoff if the human step is unfinished."
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}

const defaultCredentialConfirmTimeout = 120 * time.Second

func (r *Registry) credentialConfirmTimeout() time.Duration {
	if r != nil && r.HandoffTimeout > 0 {
		return r.HandoffTimeout
	}
	return defaultCredentialConfirmTimeout
}

func (r *Registry) browserCredentials(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	var args struct {
		Action   string `json:"action"`
		Origin   string `json:"origin"`
		Username string `json:"username"`
		Password string `json:"password"`
		Target   string `json:"target"`
		Tab      string `json:"tab"`
	}
	if err := parseArgs(argsJSON, &args); err != nil {
		return "", err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	sid := ""
	if tc != nil {
		sid = tc.SessionID
	}
	profile := r.sessionBrowserProfile(sid)
	if profile == "" && r.Browser != nil {
		profile = r.Browser.CurrentProfile()
	}

	switch action {
	case "list":
		res, err := r.Browser.ListCredentials(profile)
		if err != nil {
			return "", err
		}
		b, _ := json.MarshalIndent(res, "", "  ")
		return string(b), nil
	case "lookup":
		if strings.TrimSpace(args.Origin) == "" {
			return "", fmt.Errorf("origin required")
		}
		res, err := r.Browser.LookupCredential(profile, args.Origin, args.Username)
		if err != nil {
			return "", err
		}
		b, _ := json.MarshalIndent(res, "", "  ")
		return string(b), nil
	case "fill":
		if strings.TrimSpace(args.Origin) == "" {
			return "", fmt.Errorf("origin required")
		}
		ctx, cancel := r.browserCtx(tc)
		defer cancel()
		ctx = withOptionalTab(ctx, args.Tab)
		res, err := r.Browser.FillCredential(ctx, profile, args.Origin, args.Username, args.Target)
		if err != nil {
			return "", steerLocalBrowser(err)
		}
		b, _ := json.MarshalIndent(res, "", "  ")
		return string(b), nil
	case "store":
		return r.browserCredentialsStore(args.Origin, args.Username, args.Password, profile, tc)
	default:
		return "", fmt.Errorf("action must be list|lookup|fill|store")
	}
}

func (r *Registry) browserCredentialsStore(origin, username, password, profile string, tc *TurnContext) (string, error) {
	if strings.TrimSpace(origin) == "" {
		return "", fmt.Errorf("origin required")
	}
	if strings.TrimSpace(username) == "" {
		return "", fmt.Errorf("username required")
	}
	if password == "" {
		return "", fmt.Errorf("password required")
	}
	if browser.IsPublicSuffixOrigin(origin) {
		return "", fmt.Errorf("refusing public-suffix origin %q", origin)
	}

	sid := ""
	if tc != nil {
		sid = tc.SessionID
	}
	parent := context.Background()
	if tc != nil && tc.Ctx != nil {
		parent = tc.Ctx
	}
	timeout := r.credentialConfirmTimeout()
	if sid != "" {
		parent = browser.ContextWithSession(parent, sid)
	}
	ctx, cancel := context.WithTimeout(parent, timeout+30*time.Second)
	defer cancel()

	confirmID := uuid.NewString()
	expires := time.Now().Add(timeout)
	harnessURL := ""
	if r.PublicBaseURL != nil {
		if base := strings.TrimRight(strings.TrimSpace(r.PublicBaseURL()), "/"); base != "" {
			harnessURL = base + "/confirm/" + confirmID
		}
	}
	prompt := fmt.Sprintf("Store browser credential\norigin: %s\nusername: %s\nprofile: %s", origin, username, profile)
	store := r.confirmStore()
	wait := store.Put(HarnessConfirm{
		ID:        confirmID,
		SessionID: sid,
		Prompt:    prompt,
		Risk:      "credential_write",
		URL:       harnessURL,
		Source:    "browser_credentials",
		CreatedAt: time.Now(),
		ExpiresAt: expires,
	})
	if tc != nil && tc.OnPeerConfirm != nil {
		tc.OnPeerConfirm(map[string]interface{}{
			"id":         confirmID,
			"session_id": sid,
			"prompt":     prompt,
			"risk":       "credential_write",
			"url":        harnessURL,
			"expires_at": expires.UTC().Format(time.RFC3339),
			"source":     "browser_credentials",
		})
	}

	accepted := false
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case accepted = <-wait:
	case <-timer.C:
		accepted = false
	case <-ctx.Done():
		accepted = false
	}
	if !accepted {
		out := map[string]interface{}{
			"accepted":   false,
			"ok":         false,
			"confirm_id": confirmID,
			"origin":     origin,
			"username":   username,
			"risk":       "credential_write",
			"hint":       "Denied or timed out. Vault was not changed.",
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}

	res, err := r.Browser.StoreCredential(ctx, sid, profile, origin, username, password)
	password = ""
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	return string(b), nil
}
