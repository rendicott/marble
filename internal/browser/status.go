package browser

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const maxPreferencesBytes = 8 << 20

// ProfileDiskStatus is the Settings / browser_profile view of one configured
// profile on disk. SignedInAccounts is omitted when Preferences cannot be read.
// Cookie stores and other secrets are never included.
type ProfileDiskStatus struct {
	Name             string   `json:"name"`
	Exists           bool     `json:"exists"`
	CDPCapable       bool     `json:"cdp_capable"`
	SignedInAccounts []string `json:"signed_in_accounts,omitempty"`
}

// StatFunc is os.Stat or a test fake.
type StatFunc func(string) (os.FileInfo, error)

// ReadFileFunc is os.ReadFile or a test fake.
type ReadFileFunc func(string) ([]byte, error)

// InspectProfiles reports exists / CDP / signed-in emails for every configured profile.
func InspectProfiles(cfg Config, memoryRoot, goos, home, localApp string, stat StatFunc, readFile ReadFileFunc) map[string]ProfileDiskStatus {
	if stat == nil {
		stat = os.Stat
	}
	if readFile == nil {
		readFile = os.ReadFile
	}
	out := make(map[string]ProfileDiskStatus, len(cfg.Profiles))
	attachSet := strings.TrimSpace(cfg.AttachEndpoint) != ""
	for name, p := range cfg.Profiles {
		out[name] = inspectOneProfile(cfg, name, p, memoryRoot, goos, home, localApp, attachSet, stat, readFile)
	}
	return out
}

func inspectOneProfile(cfg Config, name string, p Profile, memoryRoot, goos, home, localApp string, attachSet bool, stat StatFunc, readFile ReadFileFunc) ProfileDiskStatus {
	st := ProfileDiskStatus{
		Name:       name,
		CDPCapable: profileCDPCapable(p, attachSet),
	}
	dir, err := ResolveUserDataDir(memoryRoot, name, p, goos, home, localApp)
	if err != nil || strings.TrimSpace(dir) == "" {
		return st
	}
	profDir := profileDirectoryPath(dir, p.ProfileDirectory)
	if profDir == "" {
		return st
	}
	fi, err := stat(profDir)
	if err != nil || fi == nil || !fi.IsDir() {
		return st
	}
	st.Exists = true
	if emails, ok := readSignedInAccounts(filepath.Join(profDir, "Preferences"), readFile); ok {
		st.SignedInAccounts = emails
	}
	return st
}

func profileCDPCapable(p Profile, attachSet bool) bool {
	kind := strings.ToLower(strings.TrimSpace(p.Kind))
	if kind == "" {
		kind = KindManaged
	}
	if kind == KindManaged {
		return true
	}
	return attachSet
}

func profileDirectoryPath(userDataDir, profileDirectory string) string {
	pd := strings.TrimSpace(profileDirectory)
	if pd == "" {
		pd = "Default"
	}
	if pd == "." || pd == ".." || strings.Contains(pd, "..") || strings.ContainsAny(pd, `/\`) {
		return ""
	}
	if filepath.Base(pd) != pd {
		return ""
	}
	return filepath.Join(userDataDir, pd)
}

// readSignedInAccounts returns account_info[].email from a Chrome Preferences
// file. Any read/parse error yields ok=false so callers omit the field.
func readSignedInAccounts(path string, readFile ReadFileFunc) ([]string, bool) {
	b, err := readFile(path)
	if err != nil || len(b) == 0 || len(b) > maxPreferencesBytes {
		return nil, false
	}
	var prefs struct {
		AccountInfo []struct {
			Email string `json:"email"`
		} `json:"account_info"`
	}
	if err := json.Unmarshal(b, &prefs); err != nil {
		return nil, false
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(prefs.AccountInfo))
	for _, a := range prefs.AccountInfo {
		email := strings.TrimSpace(a.Email)
		if email == "" || seen[email] {
			continue
		}
		seen[email] = true
		out = append(out, email)
	}
	return out, true
}

// InspectProfiles reports disk status for the live config.
func (m *Manager) InspectProfiles() map[string]ProfileDiskStatus {
	if m == nil {
		return map[string]ProfileDiskStatus{}
	}
	cfg := m.ConfigSnapshot()
	return InspectProfiles(cfg, m.MemoryRoot, m.goos(), m.home(), m.LocalApp, m.Stat, nil)
}

func (m *Manager) inspectProfile(name string, p Profile) ProfileDiskStatus {
	if m == nil {
		return ProfileDiskStatus{Name: name}
	}
	cfg := m.ConfigSnapshot()
	attachSet := strings.TrimSpace(cfg.AttachEndpoint) != ""
	stat := m.Stat
	if stat == nil {
		stat = os.Stat
	}
	return inspectOneProfile(cfg, name, p, m.MemoryRoot, m.goos(), m.home(), m.LocalApp, attachSet, stat, os.ReadFile)
}
