package browser

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LogoutResult is the Settings logout action payload. Cookie values never appear.
type LogoutResult struct {
	OK           bool     `json:"ok"`
	Profile      string   `json:"profile"`
	Kind         string   `json:"kind"`
	Running      bool     `json:"running"`
	Cleared      []string `json:"cleared"`
	Terminated   bool     `json:"terminated"`
	LockReleased bool     `json:"lock_released"`
	WipedDir     bool     `json:"wiped_dir"`
	UserDataDir  string   `json:"user_data_dir,omitempty"`
}

// Logout clears a managed profile's signed-in state.
// Running Chrome: CDP cookie/cache/storage clear, then terminate and release the lock.
// Idle profile: wipe $MEMORY/browser/profiles/<name> contents and keep the 0700 dir.
// System / attach-only profiles are refused.
func (m *Manager) Logout(ctx context.Context, profile string) (LogoutResult, error) {
	var zero LogoutResult
	if m == nil {
		return zero, fmt.Errorf("browser unavailable")
	}
	if m.Disabled {
		return zero, fmt.Errorf("browser disabled via --browser-disable")
	}
	name := strings.TrimSpace(profile)
	if name == "" {
		name = strings.TrimSpace(m.ConfigSnapshot().DefaultProfile)
	}
	if err := validProfileName(name); err != nil {
		return zero, err
	}
	cfg := m.ConfigSnapshot()
	prof, ok := cfg.Profiles[name]
	if !ok {
		return zero, fmt.Errorf("unknown browser profile %q", name)
	}
	kind := strings.ToLower(strings.TrimSpace(prof.Kind))
	if kind == "" {
		kind = KindManaged
	}
	if kind == KindSystem {
		return zero, fmt.Errorf("profile %q is the operator's own Chrome (system/attach-only) and cannot be logged out from Marble", name)
	}
	dir, err := m.managedLogoutDir(name, prof)
	if err != nil {
		return zero, err
	}

	out := LogoutResult{
		Profile:     name,
		Kind:        kind,
		Cleared:     []string{},
		UserDataDir: dir,
	}

	ep, running := m.profileCDP(ctx, name, dir)
	if running {
		if m.AttachedOnly() && m.CurrentProfile() == name {
			return zero, fmt.Errorf("profile %q is the operator's own Chrome (system/attach-only) and cannot be logged out from Marble", name)
		}
		cleared, err := m.clearProfileSession(ctx, ep)
		if err != nil {
			return zero, err
		}
		out.Running = true
		out.Cleared = cleared
		out.Terminated = m.terminateProfileChrome(name)
		releaseLock(m.MemoryRoot, dir, "")
		out.LockReleased = true
		out.OK = true
		return out, nil
	}

	if err := wipeManagedProfileContents(dir); err != nil {
		return zero, err
	}
	releaseLock(m.MemoryRoot, dir, "")
	out.Cleared = []string{"user_data_dir"}
	out.WipedDir = true
	out.LockReleased = true
	out.OK = true
	return out, nil
}

func (m *Manager) managedLogoutDir(name string, prof Profile) (string, error) {
	if m.MemoryRoot == "" {
		return "", fmt.Errorf("memory root not configured")
	}
	want := ManagedProfileDir(m.MemoryRoot, name)
	custom := strings.TrimSpace(prof.UserDataDir)
	dir := want
	if custom != "" {
		dir = custom
	}
	resolved := resolvePath(dir)
	if IsDefaultUserDataDir(resolved, m.goos(), m.home(), m.LocalApp) {
		return "", fmt.Errorf("profile %q is the operator's own Chrome (system/attach-only) and cannot be logged out from Marble", name)
	}
	root := managedProfilesRoot(m.MemoryRoot)
	if !containedIn(root, resolved) {
		return "", fmt.Errorf("refusing to log out profile %q: path is not a managed profile dir under $MEMORY/browser/profiles", name)
	}
	if fi, err := os.Lstat(resolved); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refusing to log out profile %q: managed dir is a symlink", name)
	}
	return resolved, nil
}

func (m *Manager) profileCDP(ctx context.Context, name, dir string) (string, bool) {
	m.mu.Lock()
	curName := m.profile
	curEP := m.endpoint
	curDir := m.userDir
	m.mu.Unlock()
	if curEP != "" && (curName == name || resolvePath(curDir) == resolvePath(dir)) {
		if _, err := m.probe(ctx, curEP); err == nil {
			return curEP, true
		}
	}
	info, err := readLock(lockPath(m.MemoryRoot, dir))
	if err == nil && strings.TrimSpace(info.Endpoint) != "" {
		if _, err := m.probe(ctx, info.Endpoint); err == nil {
			return info.Endpoint, true
		}
	}
	return "", false
}

func (m *Manager) clearProfileSession(ctx context.Context, endpoint string) ([]string, error) {
	m.mu.Lock()
	prevEP := m.endpoint
	m.endpoint = endpoint
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if m.endpoint == endpoint {
			m.endpoint = prevEP
		}
		m.mu.Unlock()
	}()

	m.queue.Lock()
	defer m.queue.Unlock()

	cleared := []string{}
	err := m.withPage(ctx, func(s *cdpSession) error {
		cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		_, _ = s.call(cctx, "Network.enable", nil)
		if _, err := s.call(cctx, "Network.clearBrowserCookies", nil); err != nil {
			return fmt.Errorf("clear cookies: %w", err)
		}
		cleared = append(cleared, "cookies")
		if _, err := s.call(cctx, "Network.clearBrowserCache", nil); err != nil {
			return fmt.Errorf("clear cache: %w", err)
		}
		cleared = append(cleared, "cache")
		if origin := m.pageOrigin(cctx); origin != "" {
			if _, err := s.call(cctx, "Storage.clearData", map[string]interface{}{
				"origin":       origin,
				"storageTypes": "cookies,local_storage",
			}); err == nil {
				cleared = append(cleared, "localStorage")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cleared, nil
}

func (m *Manager) pageOrigin(ctx context.Context) string {
	m.mu.Lock()
	ep := m.endpoint
	last := m.lastURL
	m.mu.Unlock()
	raw := last
	if raw == "" && ep != "" {
		if tabs, err := fetchTabs(ctx, m.http(), ep); err == nil {
			for _, t := range tabs {
				if strings.HasPrefix(t.URL, "http://") || strings.HasPrefix(t.URL, "https://") {
					raw = t.URL
					break
				}
			}
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (m *Manager) terminateProfileChrome(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.attachedOnly {
		return false
	}
	if m.profile != "" && m.profile != name {
		return false
	}
	killed := false
	if m.cmd != nil && (m.owned || m.profile == name || m.profile == "") {
		_ = m.cmd.Kill()
		killed = true
	}
	m.cmd = nil
	m.owned = false
	m.endpoint = ""
	m.runningHeadless = false
	if m.profile == name {
		m.profile = ""
		m.userDir = ""
	}
	return killed
}

func wipeManagedProfileContents(dir string) error {
	if err := ensureManagedDir(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return os.Chmod(dir, 0o700)
}
