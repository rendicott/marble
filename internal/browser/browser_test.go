package browser

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultUserDataDirRefusal(t *testing.T) {
	home := "/home/op"
	local := `C:\Users\op\AppData\Local`
	cases := []struct {
		goos string
		dir  string
	}{
		{"linux", filepath.Join(home, ".config", "google-chrome")},
		{"linux", filepath.Join(home, ".config", "chromium")},
		{"linux", filepath.Join(home, "snap", "chromium", "common", "chromium")},
		{"darwin", filepath.Join(home, "Library", "Application Support", "Google", "Chrome")},
		{"darwin", filepath.Join(home, "Library", "Application Support", "Chromium")},
		{"windows", filepath.Join(local, "Google", "Chrome", "User Data")},
		{"windows", filepath.Join(local, "Chromium", "User Data")},
	}
	for _, c := range cases {
		if !IsDefaultUserDataDir(c.dir, c.goos, home, local) {
			t.Errorf("%s %s should be default", c.goos, c.dir)
		}
		err := DefaultDirLaunchError(c.dir)
		if err == nil || !strings.Contains(err.Error(), "managed profile") || !strings.Contains(err.Error(), "attach-only") {
			t.Errorf("error should name managed-profile and attach-only alternatives: %v", err)
		}
	}
	managed := filepath.Join("/mem", "browser", "profiles", "marble")
	if IsDefaultUserDataDir(managed, "linux", home, local) {
		t.Fatal("managed dir must be accepted")
	}

	mem := t.TempDir()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	cfg.Profiles["daily"] = Profile{Kind: KindSystem, ProfileDirectory: "Default"}
	cfg.DefaultProfile = "daily"
	m := NewManager(mem, cfg)
	m.GOOS = "linux"
	m.Home = home
	m.Display = ":0"
	m.LookPath = func(string) (string, error) { return "/fake/chrome", nil }
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		t.Fatal("must not launch against default user-data-dir")
		return nil, nil
	}
	_, err := m.Ensure(context.Background(), "sess-a", "daily", false)
	if err == nil || !strings.Contains(err.Error(), "default user-data directory") {
		t.Fatalf("expected default-dir refusal, got %v", err)
	}
}

func TestManagedDirAccepted(t *testing.T) {
	mem := t.TempDir()
	dir, err := ResolveUserDataDir(mem, "marble", Profile{Kind: KindManaged}, "linux", "/home/op", "")
	if err != nil {
		t.Fatal(err)
	}
	want := resolvePath(ManagedProfileDir(mem, "marble"))
	if dir != want {
		t.Fatalf("got %s want %s", dir, want)
	}
	if IsDefaultUserDataDir(dir, "linux", "/home/op", "") {
		t.Fatal("managed path classified as default")
	}
}

func TestCookieRedaction(t *testing.T) {
	fixtures := []string{
		`Set-Cookie: sid=supersecret; Path=/`,
		`Cookie: session=abc123xyz`,
		`document.cookie = "sid=leaked"`,
		`{"cookies":[{"name":"sid","value":"secret-cookie-value"}]}`,
		`Network.getCookies returned tokens`,
		`localStorage = {"token":"abc"}`,
		`sessionStorage: {"otp":"999111"}`,
	}
	for _, in := range fixtures {
		got := ScrubResult(in)
		if strings.Contains(got, "supersecret") || strings.Contains(got, "abc123xyz") ||
			strings.Contains(got, "leaked") || strings.Contains(got, "secret-cookie-value") ||
			strings.Contains(got, `"token":"abc"`) || strings.Contains(got, "999111") {
			t.Errorf("secret survived scrub:\n in %s\nout %s", in, got)
		}
		if !strings.Contains(got, "redacted") {
			t.Errorf("expected redaction marker in %q", got)
		}
	}
	if !EvalLeaksSecrets(`return document.cookie`) {
		t.Fatal("document.cookie eval should be blocked")
	}
	if EvalLeaksSecrets(`return document.title`) {
		t.Fatal("title eval should be allowed")
	}
}

func TestLockContentionAttachOrBusy(t *testing.T) {
	mem := t.TempDir()
	fc := startFakeChrome(t)

	mk := func() *Manager {
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.Headless = true
		m := NewManager(mem, cfg)
		m.Display = ":0"
		m.LookPath = func(string) (string, error) { return "/fake/google-chrome", nil }
		m.HTTP = rewriteHTTP{base: fc.endpoint(), client: fc.srv.Client()}
		m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "--enable-automation") || strings.Contains(joined, "--user-agent") {
				t.Errorf("forbidden flag in %v", args)
			}
			if !strings.Contains(joined, "--user-data-dir=") || !strings.Contains(joined, "--remote-debugging-port=") {
				t.Errorf("missing required flags: %v", args)
			}
			return &fakeProc{pid: 7}, nil
		}
		return m
	}

	a := mk()
	res, err := a.Ensure(context.Background(), "holder-session", "", false)
	if err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	if res.Profile != "marble" {
		t.Fatalf("profile %s", res.Profile)
	}
	st, err := os.Stat(ManagedProfileDir(mem, "marble"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("profile dir mode %o", st.Mode().Perm())
	}

	b := mk()
	res2, err := b.Ensure(context.Background(), "other-session", "", false)
	if err != nil {
		t.Fatalf("second ensure should attach, got %v", err)
	}
	if !res2.Attached {
		t.Fatal("second ensure should report attached")
	}

	// Busy: live holder, CDP down.
	mem2 := t.TempDir()
	dir := ManagedProfileDir(mem2, "marble")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, err = acquireLock(mem2, dir, "live-holder", "marble", "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	c := NewManager(mem2, func() Config {
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.Headless = true
		return cfg
	}())
	c.Display = ":0"
	c.LookPath = func(string) (string, error) { return "/fake/chrome", nil }
	c.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		t.Fatal("must not launch when profile is busy")
		return nil, nil
	}
	_, err = c.Ensure(context.Background(), "intruder", "", false)
	if err == nil || !strings.Contains(err.Error(), "profile_busy") || !strings.Contains(err.Error(), "live-holder") {
		t.Fatalf("expected profile_busy with holder, got %v", err)
	}
}

func TestActVocabulary(t *testing.T) {
	want := []string{"open", "click", "click_button", "click_text", "type", "press", "eval", "wait", "set_input_files"}
	if len(ActActions) != len(want) {
		t.Fatalf("ActActions %v", ActActions)
	}
	for i, a := range want {
		if ActActions[i] != a {
			t.Fatalf("ActActions[%d]=%s want %s", i, ActActions[i], a)
		}
		if !ValidActAction(a) {
			t.Fatalf("%s should be valid", a)
		}
	}
	for _, bad := range []string{"open_gmail", "search_gmail", "screenshot", ""} {
		if ValidActAction(bad) {
			t.Fatalf("%q should be rejected", bad)
		}
	}

	mem := t.TempDir()
	fc := startFakeChrome(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	m := NewManager(mem, cfg)
	m.Display = ":0"
	m.LookPath = func(string) (string, error) { return "/fake/chrome", nil }
	m.HTTP = rewriteHTTP{base: fc.endpoint(), client: fc.srv.Client()}
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		return &fakeProc{pid: 9}, nil
	}
	if _, err := m.Ensure(context.Background(), "s", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Act(context.Background(), "open_gmail", "", "q", 0, 0); err == nil || !strings.Contains(err.Error(), "peer-only") {
		t.Fatalf("open_gmail: %v", err)
	}
	if _, err := m.Act(context.Background(), "nope", "", "", 0, 0); err == nil || !strings.Contains(err.Error(), "unknown browser action") {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := m.Act(context.Background(), "eval", "", "document.cookie", 0, 0); err == nil {
		t.Fatal("cookie eval should fail")
	}
	out, err := m.Act(context.Background(), "click_button", "", "Save", 0, 0)
	if err != nil {
		t.Fatalf("click_button: %v", err)
	}
	if !strings.Contains(out, "click_button") {
		t.Fatalf("click_button result %s", out)
	}
}

func TestLoadMissingDisabled(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled {
		t.Fatal("missing file should disable")
	}
}

func TestDisableWins(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	got := ApplyDisable(cfg, true)
	if got.Enabled {
		t.Fatal("--browser-disable must win over enabled:true")
	}
}

func TestAllowedOriginsRejectsBeforeNavigate(t *testing.T) {
	if err := CheckAllowedOrigin("https://evil.example/x", []string{"https://ok.example"}); err == nil {
		t.Fatal("expected reject")
	}
	if err := CheckAllowedOrigin("https://ok.example/x", []string{"ok.example"}); err != nil {
		t.Fatal(err)
	}
	if err := CheckAllowedOrigin("file:///etc/passwd", nil); err == nil {
		t.Fatal("file:// must be rejected")
	}
}

func TestLaunchArgsNoAutomation(t *testing.T) {
	args := LaunchArgs("/tmp/p", "Default", 9222, false)
	joined := strings.Join(args, " ")
	for _, need := range []string{"--user-data-dir=/tmp/p", "--remote-debugging-port=9222", "--no-first-run", "--no-default-browser-check"} {
		if !strings.Contains(joined, need) {
			t.Errorf("missing %s in %v", need, args)
		}
	}
	for _, ban := range []string{"--enable-automation", "--user-agent", "AutomationControlled"} {
		if strings.Contains(joined, ban) {
			t.Errorf("forbidden %s", ban)
		}
	}
}

func TestResolveConfigPath(t *testing.T) {
	if p := ResolveConfigPath("", "/mem"); p != "/mem/browser.json" {
		t.Fatalf("%s", p)
	}
}

func TestEnsureJSONShape(t *testing.T) {
	b, _ := json.Marshal(EnsureResult{Profile: "marble", Endpoint: "http://127.0.0.1:9"})
	if !strings.Contains(string(b), `"profile"`) {
		t.Fatal(string(b))
	}
}
