package tools

import (
	"strings"
	"testing"

	"github.com/rendicott/marble/internal/browser"
)

func TestBrowserToolsRegistered(t *testing.T) {
	want := map[string]bool{
		"browser_ensure": false, "browser_tabs": false, "browser_open": false,
		"browser_snapshot": false, "browser_act": false,
		"browser_profile": false, "browser_handoff": false,
	}
	for _, s := range allSpecs() {
		if _, ok := want[s.Function.Name]; ok {
			want[s.Function.Name] = true
		}
	}
	for n, ok := range want {
		if !ok {
			t.Errorf("%s missing from allSpecs", n)
		}
	}
}

func TestBrowserSpecsHiddenWhenDisabled(t *testing.T) {
	r := &Registry{}
	for _, s := range r.Specs() {
		if strings.HasPrefix(s.Function.Name, "browser_") {
			t.Fatalf("disabled registry should hide %s", s.Function.Name)
		}
	}
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	r.Browser = browser.NewManager(t.TempDir(), cfg)
	found := false
	for _, s := range r.Specs() {
		if s.Function.Name == "browser_ensure" {
			found = true
		}
	}
	if !found {
		t.Fatal("enabled browser should expose browser_ensure")
	}
}

func TestBrowserCookieRedactionOnExecute(t *testing.T) {
	r := &Registry{MaxResultChars: 32000}
	// clamp + ExecuteObserved both scrub; exercise the shared path via clampResult
	in := `Set-Cookie: sid=supersecret; Path=/` + "\n" + `document.cookie`
	got := r.clampResult("browser_snapshot", in)
	if strings.Contains(got, "supersecret") {
		t.Fatalf("cookie leaked: %s", got)
	}
	obs := r.ExecuteObserved("file_read", `{"path":"nope"}`, nil)
	_ = obs
	scrubbed := browser.ScrubResult(`{"cookies":[{"name":"sid","value":"secret-cookie-value"}]}`)
	if strings.Contains(scrubbed, "secret-cookie-value") {
		t.Fatal(scrubbed)
	}
}

func TestBrowserActVocabularyTool(t *testing.T) {
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	r := &Registry{Browser: browser.NewManager(t.TempDir(), cfg)}
	out := r.Execute("browser_act", `{"action":"open_gmail","text":"x"}`, &TurnContext{SessionID: "s"})
	if !strings.Contains(out, "error:") {
		t.Fatalf("expected error, got %s", out)
	}
}
