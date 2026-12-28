package browser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func credTestManager(t *testing.T, mem string, fc *fakeChrome) *Manager {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	m := NewManager(mem, cfg)
	m.Display = ":0"
	m.LookPath = func(string) (string, error) { return "/fake/chrome", nil }
	m.SafeStorage = func() (string, bool, error) { return legacyPeanuts, false, nil }
	m.HTTP = rewriteHTTP{base: fc.endpoint(), client: fc.srv.Client()}
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		return &fakeProc{pid: 99}, nil
	}
	return m
}

func seedProfileLogin(t *testing.T, mem, origin, user, pass string) {
	t.Helper()
	dir := filepath.Join(ManagedProfileDir(mem, "marble"), "Default")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := upsertVaultLogin(filepath.Join(dir, "Login Data"), legacyPeanuts, origin, user, pass); err != nil {
		t.Fatal(err)
	}
}

func TestFillUsesNativeKeysAndHidesSecret(t *testing.T) {
	mem := t.TempDir()
	fc := startFakeChrome(t)
	m := credTestManager(t, mem, fc)
	secret := "fill-secret-never-echo"
	seedProfileLogin(t, mem, "https://example.com", "ada", secret)
	if _, err := m.Ensure(context.Background(), "s", "", false); err != nil {
		t.Fatal(err)
	}
	res, err := m.FillCredential(context.Background(), "marble", "https://example.com", "ada", "#password")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Filled || res.Origin == "" {
		t.Fatalf("fill result %+v", res)
	}
	fc.mu.Lock()
	native := fc.native
	fc.mu.Unlock()
	if native != secret {
		t.Fatalf("native typed %q", native)
	}
	var sawRaw, sawChar bool
	for _, c := range fc.snapshotCalls() {
		if c.Method != "Input.dispatchKeyEvent" {
			continue
		}
		typ, _ := c.Params["type"].(string)
		if typ == "rawKeyDown" {
			sawRaw = true
		}
		if typ == "char" {
			sawChar = true
		}
	}
	if !sawRaw || !sawChar {
		t.Fatal("fill must dispatch rawKeyDown+char")
	}
}

func TestNativeTypeMode(t *testing.T) {
	mem := t.TempDir()
	fc := startFakeChrome(t)
	m := credTestManager(t, mem, fc)
	if _, err := m.Ensure(context.Background(), "s", "", false); err != nil {
		t.Fatal(err)
	}
	out, err := m.ActMode(context.Background(), "type", "#password", "Hi", "native", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if out != "typed" {
		t.Fatalf("out %q", out)
	}
	fc.mu.Lock()
	native, insert := fc.native, fc.typed
	fc.mu.Unlock()
	if native != "Hi" {
		t.Fatalf("native %q", native)
	}
	if insert != "" {
		t.Fatalf("insertText should not run in native mode, got %q", insert)
	}

	out, err = m.Act(context.Background(), "type", "#password", " there", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	insert = fc.typed
	fc.mu.Unlock()
	if insert != " there" {
		t.Fatalf("default insert typed %q", insert)
	}
}

func TestCredentialsRefuseSystemAndAttach(t *testing.T) {
	mem := t.TempDir()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	cfg.DefaultProfile = "daily-default"
	m := NewManager(mem, cfg)
	m.SafeStorage = func() (string, bool, error) { return legacyPeanuts, false, nil }
	_, err := m.ListCredentials("daily-default")
	if err == nil || !strings.Contains(err.Error(), "system/attach") {
		t.Fatalf("system list: %v", err)
	}
	_, err = m.StoreCredential(context.Background(), "s", "daily-default", "https://example.com", "ada", "x")
	if err == nil || !strings.Contains(err.Error(), "system/attach") {
		t.Fatalf("system store: %v", err)
	}

	cfg.DefaultProfile = "marble"
	cfg.Mode = ModeAttach
	cfg.AttachEndpoint = "http://127.0.0.1:9222"
	m = NewManager(mem, cfg)
	m.mu.Lock()
	m.attachedOnly = true
	m.mu.Unlock()
	_, err = m.LookupCredential("marble", "https://example.com", "")
	if err == nil || !strings.Contains(err.Error(), "system/attach") {
		t.Fatalf("attach lookup: %v", err)
	}
}

func TestStoreWritesLoginDataFallback(t *testing.T) {
	mem := t.TempDir()
	fc := startFakeChrome(t)
	m := credTestManager(t, mem, fc)
	if _, err := m.Ensure(context.Background(), "s", "", false); err != nil {
		t.Fatal(err)
	}
	res, err := m.StoreCredential(context.Background(), "s", "marble", "https://example.com", "ada", "stored-secret")
	if err != nil {
		t.Fatal(err)
	}
	if res.SyncedVia != "login-data" {
		t.Fatalf("synced_via %q", res.SyncedVia)
	}
	if strings.Contains(res.Origin+res.Username+res.SyncedVia, "stored-secret") {
		t.Fatal("secret leaked in store result")
	}
	path := loginDataPath(m.UserDataDir(), "Default")
	if path == "" {
		path = filepath.Join(ManagedProfileDir(mem, "marble"), "Default", "Login Data")
	}
	got, err := lookupVaultSecret(path, legacyPeanuts, "https://example.com", "ada")
	if err != nil {
		t.Fatal(err)
	}
	if got.password != "stored-secret" {
		t.Fatal("stored password mismatch")
	}
}

func TestStoreRefusesPublicSuffix(t *testing.T) {
	mem := t.TempDir()
	m := NewManager(mem, func() Config {
		c := DefaultConfig()
		c.Enabled = true
		return c
	}())
	_, err := m.StoreCredential(context.Background(), "s", "marble", "co.uk", "ada", "x")
	if err == nil || !strings.Contains(err.Error(), "public-suffix") {
		t.Fatalf("got %v", err)
	}
}
