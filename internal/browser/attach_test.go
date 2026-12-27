package browser

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAttachEndpointLoopbackOnly(t *testing.T) {
	for _, ep := range []string{
		"http://127.0.0.1:9222",
		"http://localhost:9222",
		"http://[::1]:9222",
		"127.0.0.1:9222",
	} {
		if err := checkLoopbackEndpoint(ep); err != nil {
			t.Errorf("%s should be loopback: %v", ep, err)
		}
	}
	for _, ep := range []string{
		"http://0.0.0.0:9222",
		"http://192.168.1.9:9222",
		"http://10.0.0.2:9222",
		"http://100.64.1.2:9222",
		"http://example.com:9222",
	} {
		if err := checkLoopbackEndpoint(ep); err == nil {
			t.Errorf("%s must be refused", ep)
		}
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.Mode = ModeAttach
		cfg.AttachEndpoint = ep
		if err := cfg.Validate(); err == nil {
			t.Errorf("Validate should refuse attach_endpoint %s", ep)
		}
	}
}

func TestAttachModeEnsureAndHandoffNoRelaunch(t *testing.T) {
	fc := startFakeChrome(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Mode = ModeAttach
	cfg.AttachEndpoint = fc.endpoint()
	cfg.Headless = true
	m := NewManager(t.TempDir(), cfg)
	m.Display = ":0"
	m.HTTP = fc.srv.Client()
	raised := 0
	m.Raise = func() { raised++ }
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		t.Fatal("attach mode must not launch Chrome")
		return nil, nil
	}

	res, err := m.Ensure(context.Background(), "s", "daily-default", false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Attached {
		t.Fatal("attach ensure should report attached")
	}
	if !m.AttachedOnly() {
		t.Fatal("expected attached-only session")
	}

	if _, err := m.EnsureHeadful(context.Background(), "s", "daily-default"); err != nil {
		t.Fatal(err)
	}
	if raised == 0 {
		t.Fatal("handoff on attach-only profile must raise the existing window")
	}
	if m.ownedProcess() {
		t.Fatal("attach handoff must not take ownership of daily Chrome")
	}
}

func TestAttachCDPRefusedMentionsInspect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "blocked", http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Mode = ModeAttach
	cfg.AttachEndpoint = srv.URL
	m := NewManager(t.TempDir(), cfg)
	m.HTTP = srv.Client()
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		t.Fatal("must not launch when attach CDP is refused")
		return nil, nil
	}
	_, err := m.Ensure(context.Background(), "s", "", false)
	if err == nil {
		t.Fatal("expected attach refusal")
	}
	msg := err.Error()
	if !strings.Contains(msg, "chrome://inspect") || !strings.Contains(msg, "managed profile") {
		t.Fatalf("error should name chrome://inspect and managed profile: %s", msg)
	}
}

func TestAttachNonLoopbackEnsureRefused(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Mode = ModeAttach
	cfg.AttachEndpoint = "http://192.168.0.20:9222"
	m := NewManager(t.TempDir(), cfg)
	_, err := m.Ensure(context.Background(), "s", "", false)
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected loopback refusal, got %v", err)
	}
}

func TestAttachModeTabsViaFakeCDP(t *testing.T) {
	fc := startFakeChrome(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Mode = ModeAttach
	cfg.AttachEndpoint = strings.TrimPrefix(fc.endpoint(), "http://")
	m := NewManager(t.TempDir(), cfg)
	m.HTTP = fc.srv.Client()
	if _, err := m.Ensure(context.Background(), "s", "", false); err != nil {
		t.Fatal(err)
	}
	tabs, err := m.Tabs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tabs) != 1 {
		b, _ := json.Marshal(tabs)
		t.Fatalf("tabs %s", b)
	}
}
