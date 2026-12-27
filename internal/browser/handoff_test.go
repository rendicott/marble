package browser

import (
	"context"
	"strings"
	"testing"
)

func TestHeadfulRelaunchKeepsUserDataDir(t *testing.T) {
	mem := t.TempDir()
	fc := startFakeChrome(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	m := NewManager(mem, cfg)
	m.Display = ":0"
	m.LookPath = func(string) (string, error) { return "/fake/chrome", nil }
	ready := false
	inner := rewriteHTTP{base: fc.endpoint(), client: fc.srv.Client()}
	m.HTTP = gateHTTP{ready: &ready, inner: inner}
	m.Raise = func() {}
	var launches [][]string
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		cp := append([]string{}, args...)
		launches = append(launches, cp)
		ready = true
		return &fakeProc{pid: 11}, nil
	}
	if _, err := m.Ensure(context.Background(), "s", "", false); err != nil {
		t.Fatal(err)
	}
	if !m.RunningHeadless() {
		t.Fatal("expected headless launch")
	}
	dir := m.UserDataDir()
	if dir == "" {
		t.Fatal("missing user-data-dir")
	}
	if _, err := m.EnsureHeadful(context.Background(), "s", ""); err != nil {
		t.Fatal(err)
	}
	if m.RunningHeadless() {
		t.Fatal("handoff must leave Chrome headful")
	}
	if m.UserDataDir() != dir {
		t.Fatalf("user-data-dir changed: %s vs %s", m.UserDataDir(), dir)
	}
	if len(launches) < 2 {
		t.Fatalf("expected relaunch, got %d launches", len(launches))
	}
	first := strings.Join(launches[0], " ")
	second := strings.Join(launches[len(launches)-1], " ")
	if !strings.Contains(first, "--headless=new") {
		t.Fatalf("first launch should be headless: %v", launches[0])
	}
	if strings.Contains(second, "--headless") {
		t.Fatalf("relaunch must be headful: %v", launches[len(launches)-1])
	}
	if !strings.Contains(second, "--user-data-dir="+dir) {
		t.Fatalf("relaunch must keep user-data-dir %s: %v", dir, launches[len(launches)-1])
	}
}

func TestProfileStatusOmitsCookieValues(t *testing.T) {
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
		return &fakeProc{pid: 3}, nil
	}
	if _, err := m.Ensure(context.Background(), "s", "", false); err != nil {
		t.Fatal(err)
	}
	st, err := m.StatusProfile(context.Background(), "marble")
	if err != nil {
		t.Fatal(err)
	}
	blob := strings.Join(st.SignedInHosts, ",")
	if strings.Contains(blob, "SECRETCOOKIEVALUE") {
		t.Fatalf("cookie value leaked: %+v", st)
	}
	found := false
	for _, h := range st.SignedInHosts {
		if h == "example.com" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected host example.com, got %+v", st)
	}
}
