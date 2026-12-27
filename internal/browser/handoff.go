package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// EnsureHeadful makes the profile Chrome headful and raises the window.
// If the process was launched headless, it is restarted on the same
// --user-data-dir without --headless.
func (m *Manager) EnsureHeadful(ctx context.Context, sessionID, profile string) (EnsureResult, error) {
	var zero EnsureResult
	if m == nil {
		return zero, fmt.Errorf("browser not configured")
	}
	if profile == "" {
		profile = m.CurrentProfile()
	}
	res, err := m.Ensure(ctx, sessionID, profile, false)
	if err != nil {
		return zero, err
	}
	// Attach-only (chrome://inspect / daily Chrome): raise the existing window.
	// Never kill or relaunch the operator's browser.
	if m.AttachedOnly() || !m.ownedProcess() {
		m.raiseWindow()
		return res, nil
	}
	if !m.RunningHeadless() {
		m.raiseWindow()
		return res, nil
	}

	name, prof, dir, err := m.resolveProfile(profile)
	if err != nil {
		return zero, err
	}
	if IsDefaultUserDataDir(dir, m.goos(), m.home(), m.LocalApp) {
		return zero, DefaultDirLaunchError(dir)
	}

	holder := lockHolderLabel(sessionID)
	m.mu.Lock()
	owned := m.owned
	cmd := m.cmd
	bin := m.binary
	m.mu.Unlock()

	if owned && cmd != nil {
		_ = cmd.Kill()
	}
	m.mu.Lock()
	m.cmd = nil
	m.owned = false
	m.endpoint = ""
	m.runningHeadless = false
	m.mu.Unlock()

	if bin == "" {
		bin, err = DiscoverBinary(m.Config.Binary, m.LookPath, m.Stat)
		if err != nil {
			return zero, err
		}
	}
	if strings.TrimSpace(m.display()) == "" && m.Launch == nil {
		return zero, fmt.Errorf("headful Chrome needs a display (DISPLAY or WAYLAND_DISPLAY); login handoff cannot proceed")
	}

	port := m.Config.CDPPort
	if port == 0 {
		port, err = pickFreePort()
		if err != nil {
			return zero, err
		}
	}
	endpoint := endpointForPort(port)
	args := LaunchArgs(dir, prof.ProfileDirectory, port, false)
	proc, err := m.launch(ctx, bin, args)
	if err != nil {
		return zero, fmt.Errorf("headful relaunch: %w", err)
	}
	if _, err := m.waitCDP(ctx, endpoint, 15*time.Second); err != nil {
		_ = proc.Kill()
		return zero, fmt.Errorf("headful chrome launched but CDP did not come up on %s: %w", endpoint, err)
	}
	updateLockEndpoint(m.MemoryRoot, dir, endpoint)
	m.mu.Lock()
	m.cmd = proc
	m.owned = true
	m.endpoint = endpoint
	m.profile = name
	m.userDir = dir
	m.binary = bin
	m.runningHeadless = false
	m.attachedOnly = false
	m.mu.Unlock()
	_ = holder
	m.raiseWindow()
	return m.ensureResult(ctx, name, endpoint, false)
}

func (m *Manager) raiseWindow() {
	if m != nil && m.Raise != nil {
		m.Raise()
		return
	}
	raiseChromeWindow()
}

func raiseChromeWindow() {
	// Best-effort; missing tools or no display is not fatal.
	candidates := [][]string{
		{"wmctrl", "-a", "Chrome"},
		{"wmctrl", "-a", "Chromium"},
		{"xdotool", "search", "--class", "chrome", "windowactivate"},
		{"xdotool", "search", "--class", "chromium", "windowactivate"},
	}
	for _, argv := range candidates {
		if _, err := exec.LookPath(argv[0]); err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
		cancel()
	}
}

// OpenForLogin starts the selected managed profile headful for a human sign-in.
func (m *Manager) OpenForLogin(ctx context.Context, profile string) (EnsureResult, error) {
	if m == nil || !m.Enabled() {
		return EnsureResult{}, fmt.Errorf("browser disabled — enable via $MEMORY/browser.json")
	}
	name, prof, _, err := m.resolveProfile(profile)
	if err != nil {
		return EnsureResult{}, err
	}
	if m.ConfigSnapshot().Mode == ModeAttach {
		return m.EnsureHeadful(ctx, "settings-login", name)
	}
	if strings.EqualFold(prof.Kind, KindSystem) {
		return EnsureResult{}, fmt.Errorf("profile %q is system/attach-only on Chrome 136+ (default user-data dir cannot take --remote-debugging-port). Use a Marble-managed profile for login, or set mode=attach with a loopback attach_endpoint after enabling chrome://inspect/#remote-debugging", name)
	}
	return m.EnsureHeadful(ctx, "settings-login", name)
}

func (m *Manager) ownedProcess() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.owned
}

// ProfileStatus is browser_profile action=status. Origins are hosts only.
type ProfileStatus struct {
	Profile       string   `json:"profile"`
	Kind          string   `json:"kind"`
	Label         string   `json:"label,omitempty"`
	Headless      bool     `json:"headless"`
	Running       bool     `json:"running"`
	SignedIn      string   `json:"signed_in,omitempty"` // "unknown" when origins are not cheap
	SignedInHosts []string `json:"signed_in_origins,omitempty"`
}

// ListProfiles returns configured profile names only.
func (m *Manager) ListProfiles() []map[string]string {
	if m == nil {
		return nil
	}
	out := make([]map[string]string, 0, len(m.Config.Profiles))
	for name, p := range m.Config.Profiles {
		out = append(out, map[string]string{
			"name":              name,
			"kind":              p.Kind,
			"label":             p.Label,
			"profile_directory": p.ProfileDirectory,
		})
	}
	return out
}

// HasProfile reports whether name is a configured profile.
func (m *Manager) HasProfile(name string) bool {
	if m == nil {
		return false
	}
	_, ok := m.Config.Profiles[strings.TrimSpace(name)]
	return ok
}

// StatusProfile returns signed-in origins (host only) when cheap.
func (m *Manager) StatusProfile(ctx context.Context, name string) (ProfileStatus, error) {
	var zero ProfileStatus
	resolved, prof, _, err := m.resolveProfile(name)
	if err != nil {
		return zero, err
	}
	st := ProfileStatus{
		Profile:  resolved,
		Kind:     prof.Kind,
		Label:    prof.Label,
		Headless: m.RunningHeadless(),
		Running:  m.LastURL() != "" || m.endpointReady(),
	}
	hosts, err := m.signedInHosts(ctx)
	if err != nil || hosts == nil {
		st.SignedIn = "unknown"
		return st, nil
	}
	st.SignedInHosts = hosts
	if len(hosts) == 0 {
		st.SignedIn = "unknown"
	}
	return st, nil
}

func (m *Manager) endpointReady() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.endpoint != ""
}

func (m *Manager) signedInHosts(ctx context.Context) ([]string, error) {
	if _, err := m.requireReady(ctx); err != nil {
		return nil, err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	var hosts []string
	err := m.withPage(ctx, func(s *cdpSession) error {
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		_, _ = s.call(cctx, "Network.enable", nil)
		raw, err := s.call(cctx, "Network.getAllCookies", nil)
		if err != nil {
			return err
		}
		var res struct {
			Cookies []struct {
				Domain string `json:"domain"`
			} `json:"cookies"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, c := range res.Cookies {
			h := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(c.Domain)), ".")
			if h == "" || seen[h] {
				continue
			}
			seen[h] = true
			hosts = append(hosts, h)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if hosts == nil {
		hosts = []string{}
	}
	return hosts, nil
}

// ActivePageURL returns the current tab URL if CDP is up.
func (m *Manager) ActivePageURL(ctx context.Context) string {
	if m == nil {
		return ""
	}
	ep, err := m.requireReady(ctx)
	if err != nil {
		return m.LastURL()
	}
	tabs, err := fetchTabs(ctx, m.http(), ep)
	if err != nil {
		return m.LastURL()
	}
	last := m.LastURL()
	for i := len(tabs) - 1; i >= 0; i-- {
		u := tabs[i].URL
		if last != "" && (u == last || strings.Contains(u, last)) {
			return u
		}
	}
	for i := len(tabs) - 1; i >= 0; i-- {
		u := tabs[i].URL
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			return u
		}
	}
	return last
}
