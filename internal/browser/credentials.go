package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// CredentialListResult is the list action payload (no secrets).
type CredentialListResult struct {
	Profile string       `json:"profile"`
	Entries []VaultEntry `json:"entries"`
}

// CredentialLookupResult is lookup without the secret.
type CredentialLookupResult struct {
	Origin          string `json:"origin"`
	Username        string `json:"username"`
	PasswordPresent bool   `json:"password_present"`
	CreatedAt       string `json:"created_at,omitempty"`
	ChangedAt       string `json:"changed_at,omitempty"`
}

// CredentialFillResult is fill without the secret.
type CredentialFillResult struct {
	Filled   bool   `json:"filled"`
	Selector string `json:"selector,omitempty"`
	Origin   string `json:"origin"`
	Username string `json:"username,omitempty"`
}

// CredentialStoreResult is store without the secret.
type CredentialStoreResult struct {
	Origin    string `json:"origin"`
	Username  string `json:"username"`
	SyncedVia string `json:"synced_via"`
	KeySource string `json:"key_source,omitempty"`
}

func (m *Manager) credentialProfile(sessionProfile string) (name string, prof Profile, userDir string, err error) {
	if m == nil || !m.Enabled() {
		return "", Profile{}, "", fmt.Errorf("browser disabled — enable via $MEMORY/browser.json")
	}
	name = strings.TrimSpace(sessionProfile)
	if name == "" {
		name = m.CurrentProfile()
	}
	name, prof, userDir, err = m.resolveProfile(name)
	if err != nil {
		return "", Profile{}, "", err
	}
	kind := strings.ToLower(strings.TrimSpace(prof.Kind))
	if kind == "" {
		kind = KindManaged
	}
	if kind == KindSystem || m.AttachedOnly() || strings.EqualFold(m.Config.Mode, ModeAttach) {
		return "", Profile{}, "", fmt.Errorf("credentials refused: profile %q is system/attach-only", name)
	}
	if IsDefaultUserDataDir(userDir, m.goos(), m.home(), m.LocalApp) {
		return "", Profile{}, "", fmt.Errorf("credentials refused: profile %q is system/attach-only", name)
	}
	return name, prof, userDir, nil
}

func (m *Manager) loginDBForRead(userDir, profileDir string) (string, func(), error) {
	path := loginDataPath(userDir, profileDir)
	if path == "" {
		return "", nil, fmt.Errorf("profile directory invalid")
	}
	if _, err := os.Stat(path); err != nil {
		return "", nil, err
	}
	m.mu.Lock()
	running := m.endpoint != ""
	m.mu.Unlock()
	if !running {
		return path, func() {}, nil
	}
	tmp, cleanup, err := copyLoginDataTemp(path)
	if err != nil {
		return "", nil, err
	}
	return tmp, cleanup, nil
}

// ListCredentials enumerates vault rows for a managed profile.
func (m *Manager) ListCredentials(sessionProfile string) (CredentialListResult, error) {
	var zero CredentialListResult
	name, prof, userDir, err := m.credentialProfile(sessionProfile)
	if err != nil {
		return zero, err
	}
	path, cleanup, err := m.loginDBForRead(userDir, prof.ProfileDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return CredentialListResult{Profile: name, Entries: []VaultEntry{}}, nil
		}
		return zero, err
	}
	defer cleanup()
	entries, err := listVaultEntries(path)
	if err != nil {
		return zero, err
	}
	return CredentialListResult{Profile: name, Entries: entries}, nil
}

// LookupCredential returns metadata for one vault row. The secret stays in-process.
func (m *Manager) LookupCredential(sessionProfile, origin, username string) (CredentialLookupResult, error) {
	var zero CredentialLookupResult
	_, prof, userDir, err := m.credentialProfile(sessionProfile)
	if err != nil {
		return zero, err
	}
	path, cleanup, err := m.loginDBForRead(userDir, prof.ProfileDirectory)
	if err != nil {
		return zero, fmt.Errorf("no vault entry for %s", origin)
	}
	defer cleanup()
	key := m.oscryptPassword()
	sec, err := lookupVaultSecret(path, key.password, origin, username)
	if err != nil {
		return zero, err
	}
	return CredentialLookupResult{
		Origin:          sec.Origin,
		Username:        sec.Username,
		PasswordPresent: sec.password != "",
		CreatedAt:       sec.CreatedAt,
		ChangedAt:       sec.ChangedAt,
	}, nil
}

// FillCredential decrypts a vault password and types it with native key events.
func (m *Manager) FillCredential(ctx context.Context, sessionProfile, origin, username, target string) (CredentialFillResult, error) {
	var zero CredentialFillResult
	_, prof, userDir, err := m.credentialProfile(sessionProfile)
	if err != nil {
		return zero, err
	}
	if _, err := m.requireReady(ctx); err != nil {
		return zero, err
	}
	path, cleanup, err := m.loginDBForRead(userDir, prof.ProfileDirectory)
	if err != nil {
		return zero, fmt.Errorf("no vault entry for %s", origin)
	}
	defer cleanup()
	key := m.oscryptPassword()
	sec, err := lookupVaultSecret(path, key.password, origin, username)
	if err != nil {
		return zero, err
	}
	if sec.password == "" {
		return zero, fmt.Errorf("vault entry has no password")
	}
	selector := strings.TrimSpace(target)
	m.queue.Lock()
	defer m.queue.Unlock()
	if _, err := m.listAndNote(ctx, tabFromContext(ctx)); err != nil {
		return zero, err
	}
	err = m.withPage(ctx, func(s *cdpSession) error {
		_, _ = s.call(ctx, "Runtime.enable", nil)
		if err := focusFillTarget(ctx, s, selector); err != nil {
			return err
		}
		return cdpNativeType(ctx, s, sec.password)
	})
	sec.password = ""
	if err != nil {
		return zero, err
	}
	outSel := selector
	if outSel == "" {
		outSel = "activeElement"
	}
	return CredentialFillResult{Filled: true, Selector: outSel, Origin: sec.Origin, Username: sec.Username}, nil
}

func focusFillTarget(ctx context.Context, s *cdpSession, selector string) error {
	var expr string
	if selector != "" {
		if err := validateCSSSelector(selector); err != nil {
			return err
		}
		expr = fmt.Sprintf(`(function(){
  const el = document.querySelector(%q);
  if (!el) return 'not_found';
  el.focus();
  return 'ok';
})()`, selector)
	} else {
		expr = `(function(){
  const el = document.activeElement;
  if (!el || el === document.body) return 'not_found';
  el.focus();
  return 'ok';
})()`
	}
	raw, err := s.call(ctx, "Runtime.evaluate", map[string]interface{}{
		"expression":    expr,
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
	_ = json.Unmarshal(raw, &res)
	if res.Result.Value == "not_found" {
		if selector != "" {
			return fmt.Errorf("selector not found: %s", selector)
		}
		return fmt.Errorf("not_found: no focused field")
	}
	return nil
}

// StoreCredential writes origin+username+password into the managed vault.
// Caller must already have operator Accept. Refuses public-suffix origins.
func (m *Manager) StoreCredential(ctx context.Context, sessionID, sessionProfile, origin, username, password string) (CredentialStoreResult, error) {
	var zero CredentialStoreResult
	if strings.TrimSpace(password) == "" {
		return zero, fmt.Errorf("password required")
	}
	if strings.TrimSpace(username) == "" {
		return zero, fmt.Errorf("username required")
	}
	if IsPublicSuffixOrigin(origin) {
		return zero, fmt.Errorf("refusing public-suffix origin %q", origin)
	}
	norm, err := normalizeVaultOrigin(origin)
	if err != nil {
		return zero, err
	}
	name, prof, userDir, err := m.credentialProfile(sessionProfile)
	if err != nil {
		return zero, err
	}

	if synced, err := m.tryStoreViaPasswordManager(ctx, norm, username, password); err == nil && synced {
		return CredentialStoreResult{Origin: norm, Username: username, SyncedVia: "password-manager"}, nil
	}

	wasRunning := false
	m.mu.Lock()
	wasRunning = m.endpoint != ""
	headless := m.runningHeadless
	m.mu.Unlock()
	_ = headless

	if wasRunning {
		if m.AttachedOnly() {
			return zero, fmt.Errorf("credentials refused: profile %q is system/attach-only", name)
		}
		m.Shutdown()
		releaseLock(m.MemoryRoot, userDir, "")
	}

	key := m.oscryptPassword()
	path := loginDataPath(userDir, prof.ProfileDirectory)
	if path == "" {
		return zero, fmt.Errorf("profile directory invalid")
	}
	if err := upsertVaultLogin(path, key.password, norm, username, password); err != nil {
		if wasRunning {
			_, _ = m.Ensure(ctx, sessionID, name, false)
		}
		return zero, fmt.Errorf("login data write failed")
	}

	if wasRunning {
		if _, err := m.Ensure(ctx, sessionID, name, false); err != nil {
			return CredentialStoreResult{
				Origin: norm, Username: username, SyncedVia: "login-data",
				KeySource: keySourceName(key),
			}, fmt.Errorf("stored but chrome restart failed: %w", err)
		}
	}
	return CredentialStoreResult{
		Origin:    norm,
		Username:  username,
		SyncedVia: "login-data",
		KeySource: keySourceName(key),
	}, nil
}

func keySourceName(k oscryptKey) string {
	if k.fromKeyring {
		return "keyring"
	}
	return "peanuts"
}

func (m *Manager) tryStoreViaPasswordManager(ctx context.Context, origin, username, password string) (bool, error) {
	if _, err := m.requireReady(ctx); err != nil {
		return false, err
	}
	// Probe a throwaway target so the operator's active tab is left alone.
	// WebUI add/edit via CDP is not reliably available; a failed probe falls
	// through to the Login Data write path (ADR-0044 P3.2).
	var targetID string
	err := m.withBrowser(ctx, func(s *cdpSession) error {
		raw, err := s.call(ctx, "Target.createTarget", map[string]interface{}{
			"url": "chrome://password-manager/passwords",
		})
		if err != nil {
			return err
		}
		var res struct {
			TargetID string `json:"targetId"`
		}
		_ = json.Unmarshal(raw, &res)
		targetID = res.TargetID
		if targetID == "" {
			return fmt.Errorf("password-manager target missing")
		}
		return nil
	})
	if targetID != "" {
		_ = m.withBrowser(ctx, func(s *cdpSession) error {
			_, _ = s.call(ctx, "Target.closeTarget", map[string]interface{}{"targetId": targetID})
			return nil
		})
	}
	if err != nil {
		return false, err
	}
	_ = origin
	_ = username
	_ = password
	return false, fmt.Errorf("password-manager CDP unavailable")
}
