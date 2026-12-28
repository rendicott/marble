package browser

import (
	"context"
	"strings"
	"testing"
)

func tabTestManager(t *testing.T, fc *fakeChrome) *Manager {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	m := NewManager(t.TempDir(), cfg)
	m.Display = ":0"
	m.LookPath = func(string) (string, error) { return "/fake/chrome", nil }
	m.HTTP = rewriteHTTP{base: fc.endpoint(), client: fc.srv.Client()}
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		return &fakeProc{pid: 77}, nil
	}
	if _, err := m.Ensure(context.Background(), "sess-tabs", "", false); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPopupTargetAppearsInList(t *testing.T) {
	fc := startFakeChrome(t)
	m := tabTestManager(t, fc)
	ctx := ContextWithSession(context.Background(), "sess-tabs")

	fc.addPage(fakePage{
		ID: "popup-oauth", Title: "Sign in - Google", URL: "https://accounts.google.com/o/oauth2",
		Text: "Choose an account", OpenerID: "1",
	})
	tabs, err := m.Tabs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tab := range tabs {
		if tab.ID == "popup-oauth" {
			found = true
			if tab.URL != "https://accounts.google.com/o/oauth2" {
				t.Fatalf("popup url %s", tab.URL)
			}
		}
	}
	if !found {
		t.Fatalf("popup target missing from list: %+v", tabs)
	}
}

func TestWindowOpenPopupAutoActivates(t *testing.T) {
	fc := startFakeChrome(t)
	m := tabTestManager(t, fc)
	ctx := ContextWithSession(context.Background(), "sess-tabs")

	snap, err := m.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap, "hello world") {
		t.Fatalf("initial snapshot %s", snap)
	}
	if m.ActiveTabID("sess-tabs") != "1" {
		t.Fatalf("initial active %q", m.ActiveTabID("sess-tabs"))
	}

	fc.addPage(fakePage{
		ID: "popup-oauth", Title: "Sign in - Google", URL: "https://accounts.google.com/o/oauth2",
		Text: "Continue with Google account picker", OpenerID: "1",
	})
	snap, err = m.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m.ActiveTabID("sess-tabs") != "popup-oauth" {
		t.Fatalf("popup should auto-activate, active=%q snap=%s", m.ActiveTabID("sess-tabs"), snap)
	}
	if !strings.Contains(snap, "Continue with Google account picker") {
		t.Fatalf("snapshot should see popup: %s", snap)
	}
	if !strings.Contains(snap, "active_tab: popup-oauth") {
		t.Fatalf("snapshot should name popup tab: %s", snap)
	}
}

func TestActivateTabByID(t *testing.T) {
	fc := startFakeChrome(t)
	m := tabTestManager(t, fc)
	ctx := ContextWithSession(context.Background(), "sess-tabs")

	fc.addPage(fakePage{ID: "2", Title: "Docs", URL: "https://example.com/docs", Text: "docs page"})
	if _, err := m.Tabs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.ActivateTab(ctx, "2"); err != nil {
		t.Fatal(err)
	}
	if m.ActiveTabID("sess-tabs") != "2" {
		t.Fatalf("active %q", m.ActiveTabID("sess-tabs"))
	}
	fc.mu.Lock()
	activated := fc.activated
	fc.mu.Unlock()
	if activated != "2" {
		t.Fatalf("Target.activateTarget id %q", activated)
	}
	snap, err := m.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap, "docs page") {
		t.Fatalf("snapshot after activate: %s", snap)
	}
}

func TestSnapshotExplicitTabDoesNotChangeActive(t *testing.T) {
	fc := startFakeChrome(t)
	m := tabTestManager(t, fc)
	ctx := ContextWithSession(context.Background(), "sess-tabs")

	if _, err := m.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	fc.addPage(fakePage{ID: "2", Title: "Docs", URL: "https://example.com/docs", Text: "docs page"})
	if _, err := m.Tabs(ctx); err != nil {
		t.Fatal(err)
	}
	if m.ActiveTabID("sess-tabs") != "1" {
		t.Fatalf("background list should keep active 1, got %q", m.ActiveTabID("sess-tabs"))
	}

	snap, err := m.Snapshot(ContextWithTab(ctx, "2"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap, "docs page") {
		t.Fatalf("explicit tab snapshot: %s", snap)
	}
	if m.ActiveTabID("sess-tabs") != "1" {
		t.Fatalf("explicit tab= must not change active, got %q", m.ActiveTabID("sess-tabs"))
	}
}

func TestBackgroundTargetDoesNotStealActive(t *testing.T) {
	fc := startFakeChrome(t)
	m := tabTestManager(t, fc)
	ctx := ContextWithSession(context.Background(), "sess-tabs")

	if _, err := m.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	fc.addPage(fakePage{ID: "bg-1", Title: "Background", URL: "https://example.com/bg", Text: "background tab"})
	tabs, err := m.Tabs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tab := range tabs {
		if tab.ID == "bg-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("background tab missing: %+v", tabs)
	}
	if m.ActiveTabID("sess-tabs") != "1" {
		t.Fatalf("background target stole active: %q", m.ActiveTabID("sess-tabs"))
	}
	snap, err := m.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap, "hello world") {
		t.Fatalf("snapshot should stay on original tab: %s", snap)
	}
	if strings.Contains(snap, "background tab") {
		t.Fatalf("snapshot followed background tab: %s", snap)
	}
}

func TestOpenNewTabReturnsID(t *testing.T) {
	fc := startFakeChrome(t)
	m := tabTestManager(t, fc)
	ctx := ContextWithSession(context.Background(), "sess-tabs")
	opened, id, err := m.OpenTab(ctx, "https://example.com/new", true)
	if err != nil {
		t.Fatal(err)
	}
	if opened != "https://example.com/new" {
		t.Fatalf("opened %s", opened)
	}
	if id == "" {
		t.Fatal("new_tab should return target id")
	}
	tabs, err := m.Tabs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tab := range tabs {
		if tab.ID == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("new tab %s missing from %+v", id, tabs)
	}
}
