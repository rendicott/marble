package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Process is a launched Chrome. Tests inject a fake.
type Process interface {
	PID() int
	Kill() error
}

type execProcess struct {
	cmd *exec.Cmd
}

func (p *execProcess) PID() int {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *execProcess) Kill() error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

// LaunchFunc starts Chrome with the given argv. Tests inject a fake.
type LaunchFunc func(ctx context.Context, binary string, args []string) (Process, error)

// EnsureResult is returned by browser_ensure.
type EnsureResult struct {
	Profile  string `json:"profile"`
	Binary   string `json:"binary"`
	Endpoint string `json:"endpoint"`
	Headless bool   `json:"headless"`
	Attached bool   `json:"attached"`
	Tabs     []Tab  `json:"tabs"`
}

// Manager owns discovery, launch, attach, lock, and CDP for local Chrome.
type Manager struct {
	MemoryRoot string
	Config     Config
	Disabled   bool

	LookPath func(string) (string, error)
	Stat     func(string) (os.FileInfo, error)
	Launch   LaunchFunc
	HTTP     HTTPDoer
	Dial     DialFunc
	GOOS     string
	Home     string
	LocalApp string
	Display  string
	Now      func() time.Time

	configPath string

	Raise func() // optional window raise after headful relaunch; tests inject a no-op

	mu              sync.Mutex
	cmd             Process
	owned           bool
	endpoint        string
	profile         string
	userDir         string
	binary          string
	lastURL         string
	runningHeadless bool
	attachedOnly    bool       // mode=attach: never relaunch or kill the operator Chrome
	queue           sync.Mutex // depth-1 CDP queue per manager/profile
}

// NewManager constructs a Manager. It does not launch Chrome.
func NewManager(memoryRoot string, cfg Config) *Manager {
	return &Manager{
		MemoryRoot: memoryRoot,
		Config:     applyDefaults(cfg),
		HTTP:       defaultHTTP(),
		Dial:       dialCDP,
		GOOS:       runtimeGOOS(),
		Home:       currentHome(),
		LocalApp:   currentLocalAppData(),
		Display:    os.Getenv("DISPLAY") + os.Getenv("WAYLAND_DISPLAY"),
	}
}

// Enabled reports whether local browser tools should be offered.
func (m *Manager) Enabled() bool {
	return m != nil && !m.Disabled && m.Config.Enabled
}

// SetConfigPath records where browser.json was loaded from.
func (m *Manager) SetConfigPath(path string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.configPath = path
	m.mu.Unlock()
}

// ConfigPath is the resolved browser.json path.
func (m *Manager) ConfigPath() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.configPath
}

// ConfigSnapshot returns a copy of the live config.
func (m *Manager) ConfigSnapshot() Config {
	if m == nil {
		return DefaultConfig()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Config
}

// ApplyConfig updates live config and optionally writes browser.json.
func (m *Manager) ApplyConfig(cfg Config, persist bool) error {
	if m == nil {
		return fmt.Errorf("browser unavailable")
	}
	if m.Disabled {
		return fmt.Errorf("browser disabled via --browser-disable")
	}
	cfg = applyDefaults(cfg)
	if err := cfg.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	m.Config = cfg
	path := m.configPath
	m.mu.Unlock()
	if persist {
		if path == "" {
			return fmt.Errorf("browser config path empty")
		}
		return Save(path, cfg)
	}
	return nil
}

func (m *Manager) http() HTTPDoer {
	if m.HTTP != nil {
		return m.HTTP
	}
	return defaultHTTP()
}

func (m *Manager) dial(ctx context.Context, wsURL string) (*cdpSession, error) {
	if m.Dial != nil {
		return m.Dial(ctx, wsURL)
	}
	return dialCDP(ctx, wsURL)
}

func (m *Manager) goos() string {
	if m.GOOS != "" {
		return m.GOOS
	}
	return runtimeGOOS()
}

func (m *Manager) home() string {
	if m.Home != "" {
		return m.Home
	}
	return currentHome()
}

func (m *Manager) launch(ctx context.Context, binary string, args []string) (Process, error) {
	if m.Launch != nil {
		return m.Launch(ctx, binary, args)
	}
	// Chrome must outlive the tool-call context: exec.CommandContext would
	// SIGKILL it the moment the caller's cancel() runs (ADR-0044: the profile
	// process persists across turns; we kill it explicitly on Shutdown/force).
	cmd := exec.Command(binary, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _ = cmd.Wait() }()
	return &execProcess{cmd: cmd}, nil
}

func (m *Manager) resolveProfile(name string) (string, Profile, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = m.Config.DefaultProfile
	}
	if name == "" {
		name = DefaultProfileName
	}
	p, ok := m.Config.Profiles[name]
	if !ok {
		return "", Profile{}, "", fmt.Errorf("unknown browser profile %q", name)
	}
	dir, err := ResolveUserDataDir(m.MemoryRoot, name, p, m.goos(), m.home(), m.LocalApp)
	if err != nil {
		return "", Profile{}, "", err
	}
	return name, p, dir, nil
}

func pickFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func (m *Manager) probe(ctx context.Context, endpoint string) (VersionInfo, error) {
	return fetchVersion(ctx, m.http(), endpoint)
}

func (m *Manager) waitCDP(ctx context.Context, endpoint string, timeout time.Duration) (VersionInfo, error) {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return VersionInfo{}, ctx.Err()
		}
		info, err := m.probe(ctx, endpoint)
		if err == nil {
			return info, nil
		}
		last = err
		time.Sleep(150 * time.Millisecond)
	}
	if last == nil {
		last = fmt.Errorf("cdp not ready")
	}
	return VersionInfo{}, last
}

// Ensure launches or attaches the configured profile Chrome.
func (m *Manager) Ensure(ctx context.Context, sessionID, profile string, force bool) (EnsureResult, error) {
	var zero EnsureResult
	if m == nil {
		return zero, fmt.Errorf("browser not configured")
	}
	if !m.Enabled() {
		return zero, fmt.Errorf("browser disabled — enable via $MEMORY/browser.json (\"enabled\": true) or clear --browser-disable")
	}
	if err := m.Config.Validate(); err != nil {
		return zero, err
	}

	name, prof, dir, err := m.resolveProfile(profile)
	if err != nil {
		return zero, err
	}

	mode := m.Config.Mode
	if mode == ModeAttach {
		return m.attachOnly(ctx, name, prof)
	}

	if IsDefaultUserDataDir(dir, m.goos(), m.home(), m.LocalApp) {
		return zero, DefaultDirLaunchError(dir)
	}

	if strings.EqualFold(prof.Kind, KindManaged) || strings.TrimSpace(prof.UserDataDir) == "" {
		if err := ensureManagedDir(dir); err != nil {
			return zero, err
		}
		_ = ensureManagedDir(filepath.Join(m.MemoryRoot, "browser"))
		_ = ensureManagedDir(filepath.Join(m.MemoryRoot, "browser", "profiles"))
	}

	holder := lockHolderLabel(sessionID)
	m.mu.Lock()
	already := m.endpoint
	m.mu.Unlock()

	if force {
		m.mu.Lock()
		if m.owned && m.cmd != nil {
			_ = m.cmd.Kill()
			m.cmd = nil
			m.owned = false
			m.endpoint = ""
		}
		m.mu.Unlock()
		releaseLock(m.MemoryRoot, dir, holder)
	}

	if already != "" && !force {
		if _, err := m.probe(ctx, already); err == nil {
			return m.ensureResult(ctx, name, already, true)
		}
	}

	lockInfo, heldByOther, err := acquireLock(m.MemoryRoot, dir, holder, name, already)
	if err != nil {
		return zero, err
	}
	if heldByOther {
		ep := lockInfo.Endpoint
		if ep == "" && m.Config.CDPPort > 0 {
			ep = endpointForPort(m.Config.CDPPort)
		}
		if ep != "" {
			if _, err := m.probe(ctx, ep); err == nil {
				m.mu.Lock()
				m.endpoint = ep
				m.profile = name
				m.userDir = dir
				m.owned = false
				m.attachedOnly = false
				m.mu.Unlock()
				return m.ensureResult(ctx, name, ep, true)
			}
		}
		// Same process already launched: attach to our endpoint.
		if already != "" {
			if _, err := m.probe(ctx, already); err == nil {
				return m.ensureResult(ctx, name, already, true)
			}
		}
		return zero, busyError(lockInfo)
	}

	bin, err := DiscoverBinary(m.Config.Binary, m.LookPath, m.Stat)
	if err != nil {
		releaseLock(m.MemoryRoot, dir, holder)
		return zero, err
	}

	if !m.Config.Headless && strings.TrimSpace(m.display()) == "" && m.Launch == nil {
		releaseLock(m.MemoryRoot, dir, holder)
		return zero, fmt.Errorf("headful Chrome needs a display (DISPLAY or WAYLAND_DISPLAY); set headless=true for already-authenticated non-Google pages")
	}

	port := m.Config.CDPPort
	if port == 0 {
		port, err = pickFreePort()
		if err != nil {
			releaseLock(m.MemoryRoot, dir, holder)
			return zero, err
		}
	}
	endpoint := endpointForPort(port)

	// If something is already debugging this port, attach instead of launching.
	if _, err := m.probe(ctx, endpoint); err == nil {
		updateLockEndpoint(m.MemoryRoot, dir, endpoint)
		m.mu.Lock()
		m.endpoint = endpoint
		m.profile = name
		m.userDir = dir
		m.binary = bin
		m.owned = false
		m.attachedOnly = false
		m.mu.Unlock()
		return m.ensureResult(ctx, name, endpoint, true)
	}

	headless := m.Config.Headless
	args := LaunchArgs(dir, prof.ProfileDirectory, port, headless)
	proc, err := m.launch(ctx, bin, args)
	if err != nil {
		releaseLock(m.MemoryRoot, dir, holder)
		return zero, fmt.Errorf("launch chrome: %w", err)
	}
	if _, err := m.waitCDP(ctx, endpoint, 15*time.Second); err != nil {
		_ = proc.Kill()
		releaseLock(m.MemoryRoot, dir, holder)
		return zero, fmt.Errorf("chrome launched but CDP did not come up on %s: %w", endpoint, err)
	}
	updateLockEndpoint(m.MemoryRoot, dir, endpoint)
	m.mu.Lock()
	m.cmd = proc
	m.owned = true
	m.endpoint = endpoint
	m.profile = name
	m.userDir = dir
	m.binary = bin
	m.runningHeadless = headless
	m.attachedOnly = false
	m.mu.Unlock()
	return m.ensureResult(ctx, name, endpoint, false)
}

func (m *Manager) attachOnly(ctx context.Context, name string, prof Profile) (EnsureResult, error) {
	ep := strings.TrimSpace(m.Config.AttachEndpoint)
	if ep == "" && m.Config.CDPPort > 0 {
		ep = endpointForPort(m.Config.CDPPort)
	}
	if ep == "" {
		return EnsureResult{}, fmt.Errorf("attach mode needs attach_endpoint or cdp_port (enable chrome://inspect/#remote-debugging on the daily Chrome, or use a Marble-managed profile)")
	}
	ep = normalizeAttachEndpoint(ep)
	if err := checkLoopbackEndpoint(ep); err != nil {
		return EnsureResult{}, err
	}
	if _, err := m.probe(ctx, ep); err != nil {
		return EnsureResult{}, AttachCDPError(ep, err)
	}
	m.mu.Lock()
	m.endpoint = ep
	m.profile = name
	m.owned = false
	m.runningHeadless = false
	m.attachedOnly = true
	m.cmd = nil
	m.mu.Unlock()
	_ = prof
	return m.ensureResult(ctx, name, ep, true)
}

// AttachCDPError explains a refused loopback CDP attach (Chrome 136 default-dir
// block, or inspect not enabled).
func AttachCDPError(endpoint string, err error) error {
	if err == nil {
		err = fmt.Errorf("cdp refused")
	}
	return fmt.Errorf("attach: CDP refused at %s (%v). Chrome 136+ ignores --remote-debugging-port on the default user-data directory. Enable remote debugging at chrome://inspect/#remote-debugging and click Allow on the connection, or use a Marble-managed profile (mode=launch)", endpoint, err)
}

func normalizeAttachEndpoint(ep string) string {
	ep = strings.TrimSpace(ep)
	ep = strings.TrimRight(ep, "/")
	if ep == "" {
		return ep
	}
	if !strings.HasPrefix(ep, "http://") && !strings.HasPrefix(ep, "https://") {
		ep = "http://" + ep
	}
	return ep
}

// AttachedOnly reports whether the current Chrome is an attach-mode session
// (daily profile via chrome://inspect). Handoff must raise, never relaunch.
func (m *Manager) AttachedOnly() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.attachedOnly || strings.EqualFold(m.Config.Mode, ModeAttach)
}

func (m *Manager) ensureResult(ctx context.Context, name, endpoint string, attached bool) (EnsureResult, error) {
	tabs, _ := fetchTabs(ctx, m.http(), endpoint)
	m.mu.Lock()
	bin := m.binary
	headless := m.runningHeadless
	m.mu.Unlock()
	if tabs == nil {
		tabs = []Tab{}
	}
	return EnsureResult{
		Profile:  name,
		Binary:   bin,
		Endpoint: endpoint,
		Headless: headless,
		Attached: attached,
		Tabs:     tabs,
	}, nil
}

func (m *Manager) display() string {
	if m.Display != "" {
		return m.Display
	}
	return os.Getenv("DISPLAY") + os.Getenv("WAYLAND_DISPLAY")
}

func (m *Manager) requireReady(ctx context.Context) (string, error) {
	if m == nil || !m.Enabled() {
		return "", fmt.Errorf("browser disabled — enable via $MEMORY/browser.json")
	}
	m.mu.Lock()
	ep := m.endpoint
	m.mu.Unlock()
	if ep == "" {
		return "", fmt.Errorf("browser not started — call browser_ensure first")
	}
	if _, err := m.probe(ctx, ep); err != nil {
		return "", fmt.Errorf("browser CDP not reachable at %s: %w", ep, err)
	}
	return ep, nil
}

// Tabs lists page targets.
func (m *Manager) Tabs(ctx context.Context) ([]Tab, error) {
	ep, err := m.requireReady(ctx)
	if err != nil {
		return nil, err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	return fetchTabs(ctx, m.http(), ep)
}

// Open navigates or opens a new tab. Honours allowed_origins.
func (m *Manager) Open(ctx context.Context, rawURL string, newTab bool) (string, error) {
	if err := CheckAllowedOrigin(rawURL, m.Config.AllowedOrigins); err != nil {
		return "", err
	}
	u, err := NormalizeURL(rawURL)
	if err != nil {
		return "", err
	}
	if _, err := m.requireReady(ctx); err != nil {
		return "", err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	if newTab {
		if err := m.openNewTab(ctx, u.String()); err != nil {
			return "", err
		}
	} else {
		if err := m.navigate(ctx, u.String()); err != nil {
			return "", err
		}
	}
	m.setLastURL(u.String())
	return u.String(), nil
}

func (m *Manager) navigate(ctx context.Context, urlStr string) error {
	return m.withPage(ctx, func(s *cdpSession) error {
		cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		_, _ = s.call(cctx, "Page.enable", nil)
		_, err := s.call(cctx, "Page.navigate", map[string]interface{}{"url": urlStr})
		if err != nil {
			return err
		}
		time.Sleep(400 * time.Millisecond)
		return nil
	})
}

func (m *Manager) openNewTab(ctx context.Context, urlStr string) error {
	return m.withPage(ctx, func(s *cdpSession) error {
		_, err := s.call(ctx, "Target.createTarget", map[string]interface{}{"url": urlStr})
		return err
	})
}

// Snapshot returns peer-shaped page text for the active tab.
func (m *Manager) Snapshot(ctx context.Context) (string, error) {
	ep, err := m.requireReady(ctx)
	if err != nil {
		return "", err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	tabs, err := fetchTabs(ctx, m.http(), ep)
	if err != nil {
		return "", err
	}
	tabsJSON, _ := json.MarshalIndent(publicTabs(tabs), "", "  ")
	var bodyText string
	sctx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()
	err = m.withPage(sctx, func(s *cdpSession) error {
		_, _ = s.call(sctx, "Runtime.enable", nil)
		raw, err := s.call(sctx, "Runtime.evaluate", map[string]interface{}{
			"expression":    snapshotExpr,
			"returnByValue": true,
		})
		if err != nil {
			return err
		}
		var res struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			bodyText = string(raw)
			return nil
		}
		bodyText = res.Result.Value
		var pretty map[string]interface{}
		if json.Unmarshal([]byte(bodyText), &pretty) == nil {
			if u, ok := pretty["url"].(string); ok && u != "" {
				m.setLastURL(u)
			}
		}
		return nil
	})
	if err != nil {
		out := "tabs:\n" + string(tabsJSON) + "\n\nsnapshot error: " + err.Error() +
			"\n// tip: page may be stuck. Re-open the URL, wait, or browser_snapshot again.\n"
		return ScrubResult(out), nil
	}
	if IsBotWall(bodyText) {
		bodyText += "\n\n// WARNING: bot_wall interstitial detected. Stop CDP retries; browser_snapshot or report.\n"
	} else if IsAuthWall(m.LastURL(), bodyText) {
		bodyText += "\n\n// WARNING: " + AuthWallHint + "\n"
	}
	out := "tabs:\n" + string(tabsJSON) + "\n\nactive_page:\n"
	if bodyText != "" {
		var pretty map[string]interface{}
		if json.Unmarshal([]byte(bodyText), &pretty) == nil {
			b, _ := json.MarshalIndent(pretty, "", "  ")
			out += string(b)
		} else {
			out += bodyText
		}
	}
	return ScrubResult(out), nil
}

func publicTabs(tabs []Tab) []map[string]string {
	rows := make([]map[string]string, 0, len(tabs))
	for _, t := range tabs {
		rows = append(rows, map[string]string{"id": t.ID, "title": t.Title, "url": t.URL})
	}
	return rows
}

func (m *Manager) withPage(ctx context.Context, fn func(*cdpSession) error) error {
	wsURL, err := m.activePageWS(ctx)
	if err != nil {
		return err
	}
	s, err := m.dial(ctx, wsURL)
	if err != nil {
		return err
	}
	defer s.close()
	return fn(s)
}

func (m *Manager) activePageWS(ctx context.Context) (string, error) {
	m.mu.Lock()
	ep := m.endpoint
	last := m.lastURL
	m.mu.Unlock()
	tabs, err := fetchTabs(ctx, m.http(), ep)
	if err != nil {
		return "", err
	}
	var lastHit, https, blank, other string
	for i := len(tabs) - 1; i >= 0; i-- {
		t := tabs[i]
		if t.WSURL == "" {
			continue
		}
		u := t.URL
		switch {
		case u == "about:blank" || u == "" || strings.Contains(u, "chrome://newtab"):
			if blank == "" {
				blank = t.WSURL
			}
		case last != "" && (u == last || strings.Contains(u, last) || strings.Contains(last, u)):
			if lastHit == "" {
				lastHit = t.WSURL
			}
		case strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://"):
			if https == "" {
				https = t.WSURL
			}
		default:
			if other == "" {
				other = t.WSURL
			}
		}
	}
	for _, cand := range []string{lastHit, https, blank, other} {
		if cand != "" {
			return cand, nil
		}
	}
	if len(tabs) > 0 && tabs[0].WSURL != "" {
		return tabs[0].WSURL, nil
	}
	return "", fmt.Errorf("no page websocket")
}

func (m *Manager) setLastURL(u string) {
	if u == "" {
		return
	}
	m.mu.Lock()
	m.lastURL = u
	m.mu.Unlock()
}

// LastURL is the most recently observed page URL.
func (m *Manager) LastURL() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastURL
}

// RunningHeadless reports whether the current Chrome was launched headless.
func (m *Manager) RunningHeadless() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runningHeadless
}

// UserDataDir is the resolved --user-data-dir of the current profile Chrome.
func (m *Manager) UserDataDir() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.userDir
}

// CurrentProfile is the last ensured profile name.
func (m *Manager) CurrentProfile() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.profile
}

const snapshotExpr = `(function(){
  const t = document.title || '';
  const u = location.href || '';
  let text = '';
  try {
    text = document.body ? (document.body.innerText || document.body.textContent || '') : '';
  } catch(e) { text = String(e); }
  text = text.replace(/\s+\n/g, '\n').replace(/\n{3,}/g, '\n\n').trim();
  if (text.length > 10000) text = text.slice(0, 10000) + '\n…[truncated]';
  const buttons = [];
  document.querySelectorAll('button, a, [role="button"], input[type="button"], input[type="submit"]').forEach((el) => {
    if (buttons.length >= 30) return;
    const label = ((el.getAttribute('aria-label') || '') + ' ' + (el.innerText || el.value || '')).replace(/\s+/g, ' ').trim();
    if (!label || label.length < 2 || label.length > 80) return;
    buttons.push(label.slice(0, 80));
  });
  return JSON.stringify({title:t, url:u, text:text, buttons: buttons});
})()`
