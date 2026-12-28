package browser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func logoutTestManager(t *testing.T, mem string, fc *fakeChrome) (*Manager, *fakeProc) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	m := NewManager(mem, cfg)
	m.Display = ":0"
	m.LookPath = func(string) (string, error) { return "/fake/google-chrome", nil }
	proc := &fakeProc{pid: 4242}
	ready := false
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		ready = true
		return proc, nil
	}
	if fc != nil {
		inner := rewriteHTTP{base: fc.endpoint(), client: fc.srv.Client()}
		m.HTTP = gateHTTP{ready: &ready, inner: inner}
	}
	return m, proc
}

func TestLogoutClearsCookiesWhenRunning(t *testing.T) {
	mem := t.TempDir()
	fc := startFakeChrome(t)
	m, proc := logoutTestManager(t, mem, fc)
	if _, err := m.Ensure(context.Background(), "sess", "marble", false); err != nil {
		t.Fatal(err)
	}
	res, err := m.Logout(context.Background(), "marble")
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || !res.Running || !res.Terminated || !res.LockReleased {
		t.Fatalf("result %+v", res)
	}
	if !proc.wasKilled() {
		t.Fatal("expected Chrome process to be terminated")
	}
	gotCookie, gotCache := false, false
	for _, c := range fc.snapshotCalls() {
		switch c.Method {
		case "Network.clearBrowserCookies":
			gotCookie = true
		case "Network.clearBrowserCache":
			gotCache = true
		}
	}
	if !gotCookie || !gotCache {
		t.Fatalf("cookie/cache clear not called: %+v", fc.snapshotCalls())
	}
	if !containsAll(res.Cleared, "cookies", "cache") {
		t.Fatalf("cleared %v", res.Cleared)
	}
	if _, err := os.Stat(lockPath(mem, ManagedProfileDir(mem, "marble"))); !os.IsNotExist(err) {
		t.Fatalf("lock should be released: %v", err)
	}
}

func TestLogoutWipesDirWhenNotRunning(t *testing.T) {
	mem := t.TempDir()
	dir := ManagedProfileDir(mem, "marble")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cookieFile := filepath.Join(dir, "Cookies")
	if err := os.WriteFile(cookieFile, []byte("secret-cookie-store"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, _ := logoutTestManager(t, mem, nil)
	res, err := m.Logout(context.Background(), "marble")
	if err != nil {
		t.Fatal(err)
	}
	if res.Running || !res.WipedDir {
		t.Fatalf("expected idle wipe, got %+v", res)
	}
	if _, err := os.Stat(cookieFile); !os.IsNotExist(err) {
		t.Fatal("profile contents should be deleted")
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !st.IsDir() {
		t.Fatal("profile dir should be kept")
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
}

func TestLogoutRefusesSystemProfile(t *testing.T) {
	mem := t.TempDir()
	m, _ := logoutTestManager(t, mem, nil)
	_, err := m.Logout(context.Background(), "daily-default")
	if err == nil {
		t.Fatal("expected refusal")
	}
	if !strings.Contains(err.Error(), "operator's own Chrome") {
		t.Fatalf("error should explain system profile: %v", err)
	}
}

func TestLogoutRejectsPathEscape(t *testing.T) {
	mem := t.TempDir()
	m, _ := logoutTestManager(t, mem, nil)
	if _, err := m.Logout(context.Background(), "../outside"); err == nil {
		t.Fatal("expected path-escape rejection")
	}

	outside := t.TempDir()
	secret := filepath.Join(outside, "Cookies")
	if err := os.WriteFile(secret, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := m.ConfigSnapshot()
	cfg.Profiles["escape"] = Profile{Kind: KindManaged, UserDataDir: outside, ProfileDirectory: "Default"}
	m.Config = cfg
	_, err := m.Logout(context.Background(), "escape")
	if err == nil || !strings.Contains(err.Error(), "managed profile dir") {
		t.Fatalf("expected managed-dir refusal, got %v", err)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal("outside path must not be touched")
	}
}

func containsAll(got []string, want ...string) bool {
	set := map[string]bool{}
	for _, g := range got {
		set[g] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}
