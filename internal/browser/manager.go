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
	// Exited returns a channel closed when the process has been reaped.
	Exited() <-chan struct{}
}

type execProcess struct {
	cmd    *exec.Cmd
	exited chan struct{}
}

func (p *execProcess) PID() int {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *execProcess) Exited() <-chan struct{} {
	if p == nil || p.exited == nil {
		c := make(chan struct{})
		close(c)
		return c
	}
	return p.exited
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

	// SafeStorage, if set, returns the Chrome OSCrypt password. Tests inject peanuts.
	SafeStorage func() (secret string, fromKeyring bool, err error)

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

	// Per-session active tab (CDP targetId) and previously seen page targets.
	// Concurrent Marble sessions share one Chrome; each keeps its own active id.
	activeTab map[string]string
	seenTabs  map[string]map[string]struct{}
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
		activeTab:  map[string]string{},
		seenTabs:   map[string]map[string]struct{}{},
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
	proc := &execProcess{cmd: cmd, exited: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(proc.exited) }()
	return proc, nil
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
	ctx = ContextWithSession(ctx, sessionID)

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
		m.resetTabStateLocked()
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
	m.resetTabStateLocked()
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
	tabs, _ := m.listAndNote(ctx, "")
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

// Tabs lists page targets, including window.open popups.
func (m *Manager) Tabs(ctx context.Context) ([]Tab, error) {
	if _, err := m.requireReady(ctx); err != nil {
		return nil, err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	return m.listAndNote(ctx, "")
}

// ActivateTab brings a page target to the front and makes it the session's active tab.
func (m *Manager) ActivateTab(ctx context.Context, tabID string) error {
	tabID = strings.TrimSpace(tabID)
	if tabID == "" {
		return fmt.Errorf("tab id required")
	}
	if _, err := m.requireReady(ctx); err != nil {
		return err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	tabs, err := m.listAndNote(ctx, "")
	if err != nil {
		return err
	}
	tab, ok := findTab(tabs, tabID)
	if !ok {
		return fmt.Errorf("unknown tab %q", tabID)
	}
	if err := m.activateTarget(ctx, tab); err != nil {
		return err
	}
	m.setActiveTab(SessionFromContext(ctx), tab.ID)
	if tab.URL != "" {
		m.setLastURL(tab.URL)
	}
	return nil
}

// Open navigates or opens a new tab. Honours allowed_origins.
func (m *Manager) Open(ctx context.Context, rawURL string, newTab bool) (string, error) {
	opened, _, err := m.OpenTab(ctx, rawURL, newTab)
	return opened, err
}

// OpenTab navigates or opens a new tab and returns the URL plus the CDP target id.
// An explicit tab= on ctx operates on that tab without changing the session active tab.
func (m *Manager) OpenTab(ctx context.Context, rawURL string, newTab bool) (string, string, error) {
	if err := CheckAllowedOrigin(rawURL, m.Config.AllowedOrigins); err != nil {
		return "", "", err
	}
	u, err := NormalizeURL(rawURL)
	if err != nil {
		return "", "", err
	}
	if _, err := m.requireReady(ctx); err != nil {
		return "", "", err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	explicit := strings.TrimSpace(tabFromContext(ctx))
	if newTab {
		id, err := m.openNewTab(ctx, u.String())
		if err != nil {
			return "", "", err
		}
		m.setLastURL(u.String())
		if explicit == "" && id != "" {
			m.setActiveTab(SessionFromContext(ctx), id)
		}
		return u.String(), id, nil
	}
	if err := m.navigate(ctx, u.String()); err != nil {
		return "", "", err
	}
	m.setLastURL(u.String())
	id := explicit
	if id == "" {
		id = m.activeTabID(SessionFromContext(ctx))
	}
	return u.String(), id, nil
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

func (m *Manager) openNewTab(ctx context.Context, urlStr string) (string, error) {
	var targetID string
	err := m.withBrowser(ctx, func(s *cdpSession) error {
		raw, err := s.call(ctx, "Target.createTarget", map[string]interface{}{"url": urlStr})
		if err != nil {
			return err
		}
		var res struct {
			TargetID string `json:"targetId"`
		}
		_ = json.Unmarshal(raw, &res)
		targetID = res.TargetID
		return nil
	})
	if err != nil {
		// Page-level sessions on some Chrome builds still accept Target.createTarget.
		err = m.withPage(ctx, func(s *cdpSession) error {
			raw, e := s.call(ctx, "Target.createTarget", map[string]interface{}{"url": urlStr})
			if e != nil {
				return e
			}
			var res struct {
				TargetID string `json:"targetId"`
			}
			_ = json.Unmarshal(raw, &res)
			targetID = res.TargetID
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	if targetID == "" {
		tabs, lerr := m.listAndNote(ctx, "")
		if lerr == nil {
			for i := len(tabs) - 1; i >= 0; i-- {
				if tabs[i].URL == urlStr || strings.Contains(tabs[i].URL, urlStr) {
					targetID = tabs[i].ID
					break
				}
			}
		}
	}
	return targetID, nil
}

// Snapshot returns peer-shaped page text for the active tab (or ctx tab=).
func (m *Manager) Snapshot(ctx context.Context) (string, error) {
	if _, err := m.requireReady(ctx); err != nil {
		return "", err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	tabs, err := m.listAndNote(ctx, tabFromContext(ctx))
	if err != nil {
		return "", err
	}
	tabsJSON, _ := json.MarshalIndent(publicTabs(tabs), "", "  ")
	activeID := strings.TrimSpace(tabFromContext(ctx))
	if activeID == "" {
		activeID = m.activeTabID(SessionFromContext(ctx))
	}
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
	head := "tabs:\n" + string(tabsJSON) + "\n"
	if activeID != "" {
		head += "active_tab: " + activeID + "\n"
	}
	if err != nil {
		out := head + "\nsnapshot error: " + err.Error() +
			"\n// tip: page may be stuck. Re-open the URL, wait, or browser_snapshot again.\n"
		return ScrubResult(out), nil
	}
	if IsBotWall(bodyText) {
		bodyText += "\n\n// WARNING: bot_wall interstitial detected. Stop CDP retries; browser_snapshot or report.\n"
	} else if IsAuthWall(m.LastURL(), bodyText) {
		bodyText += "\n\n// WARNING: " + AuthWallHint + "\n"
	}
	out := head + "\nactive_page:\n"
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
	wsURL, err := m.pageWS(ctx, tabFromContext(ctx))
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

func (m *Manager) withBrowser(ctx context.Context, fn func(*cdpSession) error) error {
	wsURL, err := m.browserWS(ctx)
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

func (m *Manager) browserWS(ctx context.Context) (string, error) {
	m.mu.Lock()
	ep := m.endpoint
	m.mu.Unlock()
	if ep == "" {
		return "", fmt.Errorf("browser not started — call browser_ensure first")
	}
	info, err := m.probe(ctx, ep)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(info.WebSocketDebuggerURL) == "" {
		return "", fmt.Errorf("no browser websocket")
	}
	return info.WebSocketDebuggerURL, nil
}

func (m *Manager) listAndNote(ctx context.Context, explicitTab string) ([]Tab, error) {
	m.mu.Lock()
	ep := m.endpoint
	m.mu.Unlock()
	if ep == "" {
		return nil, fmt.Errorf("browser not started — call browser_ensure first")
	}
	tabs, err := fetchTabs(ctx, m.http(), ep)
	if err != nil {
		return nil, err
	}
	if infos, ierr := m.fetchTargetInfos(ctx); ierr == nil {
		tabs = mergeOpenerIDs(tabs, infos)
	}
	m.noteTabs(SessionFromContext(ctx), tabs, explicitTab)
	return tabs, nil
}

func (m *Manager) fetchTargetInfos(ctx context.Context) ([]targetInfo, error) {
	var infos []targetInfo
	err := m.withBrowser(ctx, func(s *cdpSession) error {
		raw, err := s.call(ctx, "Target.getTargets", nil)
		if err != nil {
			return err
		}
		var res struct {
			TargetInfos []targetInfo `json:"targetInfos"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return err
		}
		infos = res.TargetInfos
		return nil
	})
	return infos, err
}

func (m *Manager) noteTabs(sessionID string, tabs []Tab, explicitTab string) {
	if m == nil {
		return
	}
	live := make(map[string]Tab, len(tabs))
	for _, t := range tabs {
		if t.ID != "" {
			live[t.ID] = t
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeTab == nil {
		m.activeTab = map[string]string{}
	}
	if m.seenTabs == nil {
		m.seenTabs = map[string]map[string]struct{}{}
	}
	seen := m.seenTabs[sessionID]
	if seen == nil {
		seen = map[string]struct{}{}
		m.seenTabs[sessionID] = seen
	}
	var newestPopup string
	for _, t := range tabs {
		if t.ID == "" {
			continue
		}
		_, already := seen[t.ID]
		seen[t.ID] = struct{}{}
		if already {
			continue
		}
		// window.open popups carry openerId. Background targets (createTarget,
		// restored tabs) do not steal the session's active tab.
		if t.OpenerID != "" {
			newestPopup = t.ID
		}
	}
	active := m.activeTab[sessionID]
	if active != "" {
		if _, ok := live[active]; !ok {
			active = ""
			m.activeTab[sessionID] = ""
		}
	}
	if newestPopup != "" && strings.TrimSpace(explicitTab) == "" {
		m.activeTab[sessionID] = newestPopup
		return
	}
	if active == "" {
		if id := pickDefaultTab(tabs, m.lastURL); id != "" {
			m.activeTab[sessionID] = id
		}
	}
}

func pickDefaultTab(tabs []Tab, last string) string {
	var lastHit, https, blank, other, first string
	for i := len(tabs) - 1; i >= 0; i-- {
		t := tabs[i]
		if t.ID == "" {
			continue
		}
		if first == "" {
			first = t.ID
		}
		u := t.URL
		switch {
		case u == "about:blank" || u == "" || strings.Contains(u, "chrome://newtab"):
			if blank == "" {
				blank = t.ID
			}
		case last != "" && (u == last || strings.Contains(u, last) || strings.Contains(last, u)):
			if lastHit == "" {
				lastHit = t.ID
			}
		case strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://"):
			if https == "" {
				https = t.ID
			}
		default:
			if other == "" {
				other = t.ID
			}
		}
	}
	for _, cand := range []string{lastHit, https, blank, other, first} {
		if cand != "" {
			return cand
		}
	}
	return ""
}

func (m *Manager) pageWS(ctx context.Context, tabID string) (string, error) {
	tabs, err := m.listAndNote(ctx, tabID)
	if err != nil {
		return "", err
	}
	want := strings.TrimSpace(tabID)
	if want == "" {
		want = m.activeTabID(SessionFromContext(ctx))
	}
	if want != "" {
		tab, ok := findTab(tabs, want)
		if !ok {
			return "", fmt.Errorf("unknown tab %q", want)
		}
		if tab.WSURL == "" {
			return "", fmt.Errorf("tab %q has no websocket", want)
		}
		return tab.WSURL, nil
	}
	if len(tabs) > 0 && tabs[0].WSURL != "" {
		return tabs[0].WSURL, nil
	}
	return "", fmt.Errorf("no page websocket")
}

func (m *Manager) activateTarget(ctx context.Context, tab Tab) error {
	err := m.withBrowser(ctx, func(s *cdpSession) error {
		_, e := s.call(ctx, "Target.activateTarget", map[string]interface{}{"targetId": tab.ID})
		return e
	})
	if err == nil {
		return nil
	}
	if tab.WSURL == "" {
		return err
	}
	s, derr := m.dial(ctx, tab.WSURL)
	if derr != nil {
		return err
	}
	defer s.close()
	_, berr := s.call(ctx, "Page.bringToFront", nil)
	if berr != nil {
		return err
	}
	return nil
}

func findTab(tabs []Tab, id string) (Tab, bool) {
	for _, t := range tabs {
		if t.ID == id {
			return t, true
		}
	}
	return Tab{}, false
}

func (m *Manager) setActiveTab(sessionID, tabID string) {
	if m == nil || tabID == "" {
		return
	}
	m.mu.Lock()
	if m.activeTab == nil {
		m.activeTab = map[string]string{}
	}
	m.activeTab[sessionID] = tabID
	m.mu.Unlock()
}

func (m *Manager) activeTabID(sessionID string) string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeTab == nil {
		return ""
	}
	return m.activeTab[sessionID]
}

// ActiveTabID is the session's current CDP target id, if known.
func (m *Manager) ActiveTabID(sessionID string) string {
	return m.activeTabID(sessionID)
}

func (m *Manager) resetTabStateLocked() {
	m.activeTab = map[string]string{}
	m.seenTabs = map[string]map[string]struct{}{}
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

// Shutdown stops a Chrome process this manager launched. Attach-only sessions
// are left running. The profile directory is not wiped.
func (m *Manager) Shutdown() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.attachedOnly {
		return
	}
	if m.owned && m.cmd != nil {
		_ = m.cmd.Kill()
		// Block until the reaper closes Exited so a following Login Data
		// write cannot race Chrome's shutdown flush.
		select {
		case <-m.cmd.Exited():
		case <-time.After(5 * time.Second):
		}
	}
	m.cmd = nil
	m.owned = false
	m.endpoint = ""
	m.runningHeadless = false
	m.resetTabStateLocked()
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
