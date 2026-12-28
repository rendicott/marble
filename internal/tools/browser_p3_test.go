package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/browser"
)

func p3Registry(t *testing.T, fc *p1FakeChrome) *Registry {
	t.Helper()
	r := p1Registry(t, fc)
	r.Browser.SafeStorage = func() (string, bool, error) { return "peanuts", false, nil }
	r.HandoffTimeout = 2 * time.Second
	return r
}

func seedP3Login(t *testing.T, r *Registry, origin, user, pass string) {
	t.Helper()
	dir := filepath.Join(browser.ManagedProfileDir(r.Browser.MemoryRoot, "marble"), "Default")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Use the browser vault writer via StoreCredential after Ensure would restart
	// Chrome; seed with a direct store on an idle manager copy of the same dir.
	idle := browser.NewManager(r.Browser.MemoryRoot, r.Browser.Config)
	idle.SafeStorage = r.Browser.SafeStorage
	if _, err := idle.StoreCredential(context.Background(), "seed", "marble", origin, user, pass); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserCredentialsRegistered(t *testing.T) {
	found := false
	for _, s := range allSpecs() {
		if s.Function.Name == "browser_credentials" {
			found = true
			if !strings.Contains(s.Function.Description, "list|lookup|fill|store") {
				t.Fatalf("description %s", s.Function.Description)
			}
		}
	}
	if !found {
		t.Fatal("browser_credentials missing")
	}
}

func TestPasswordArgRedactedInExecute(t *testing.T) {
	r := &Registry{MaxResultChars: 32000}
	secret := "paste-secret-xyz"
	args := `{"action":"store","origin":"https://example.com","username":"ada","password":"` + secret + `"}`
	red := RedactPasswordArgs(args)
	if strings.Contains(red, secret) {
		t.Fatalf("args still contain secret: %s", red)
	}
	if !strings.Contains(red, "[redacted:password]") {
		t.Fatalf("missing marker: %s", red)
	}
	obs := r.ExecuteObserved("file_read", args, nil)
	if strings.Contains(obs.Text, secret) {
		t.Fatalf("result leaked password: %s", obs.Text)
	}
}

func TestBrowserCredentialsStoreGateAndRefusals(t *testing.T) {
	fc := startP1FakeChrome(t)
	r := p3Registry(t, fc)
	tc := &TurnContext{SessionID: "sess-c"}
	if _, err := r.Browser.Ensure(context.Background(), "sess-c", "", false); err != nil {
		t.Fatal(err)
	}

	out := r.Execute("browser_credentials", `{"action":"store","origin":"co.uk","username":"ada","password":"nope"}`, tc)
	if !strings.Contains(out, "public-suffix") {
		t.Fatalf("public suffix: %s", out)
	}

	done := make(chan string, 1)
	go func() {
		done <- r.Execute("browser_credentials", `{"action":"store","origin":"https://example.com","username":"ada","password":"gate-secret"}`, tc)
	}()
	var id string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list := r.Confirms.List("sess-c")
		if len(list) == 1 {
			id = list[0].ID
			if list[0].Risk != "credential_write" {
				t.Fatalf("risk %s", list[0].Risk)
			}
			if !strings.Contains(list[0].Prompt, "https://example.com") {
				t.Fatalf("prompt should show origin: %s", list[0].Prompt)
			}
			if strings.Contains(list[0].Prompt, "gate-secret") {
				t.Fatal("confirm prompt leaked password")
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("store confirm never appeared")
	}
	if err := r.Confirms.Resolve(id, false); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if strings.Contains(got, "gate-secret") {
			t.Fatalf("deny leaked secret: %s", got)
		}
		if !strings.Contains(got, `"accepted":false`) && !strings.Contains(got, `"accepted": false`) {
			t.Fatalf("deny result: %s", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deny did not return")
	}

	done = make(chan string, 1)
	go func() {
		done <- r.Execute("browser_credentials", `{"action":"store","origin":"https://example.com","username":"ada","password":"gate-secret"}`, tc)
	}()
	id = ""
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list := r.Confirms.List("sess-c")
		if len(list) == 1 {
			id = list[0].ID
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("accept confirm never appeared")
	}
	if err := r.Confirms.Resolve(id, true); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if strings.Contains(got, "gate-secret") {
			t.Fatalf("store result leaked secret: %s", got)
		}
		if strings.Contains(got, "error:") {
			t.Fatalf("store accept: %s", got)
		}
		if !strings.Contains(got, "login-data") && !strings.Contains(got, "password-manager") {
			t.Fatalf("store result: %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("store did not resume after Accept")
	}

	listed := r.Execute("browser_credentials", `{"action":"list"}`, tc)
	if strings.Contains(listed, "gate-secret") {
		t.Fatalf("list leaked secret: %s", listed)
	}
	if !strings.Contains(listed, "ada") {
		t.Fatalf("list missing username: %s", listed)
	}
	look := r.Execute("browser_credentials", `{"action":"lookup","origin":"https://example.com","username":"ada"}`, tc)
	if strings.Contains(look, "gate-secret") {
		t.Fatalf("lookup leaked secret: %s", look)
	}
	if !strings.Contains(look, "password_present") {
		t.Fatalf("lookup: %s", look)
	}
}

func TestBrowserCredentialsFillHidesSecret(t *testing.T) {
	fc := startP1FakeChrome(t)
	r := p3Registry(t, fc)
	tc := &TurnContext{SessionID: "sess-f"}
	secret := "fill-tool-secret"
	seedP3Login(t, r, "https://example.com", "ada", secret)
	if _, err := r.Browser.Ensure(context.Background(), "sess-f", "", false); err != nil {
		t.Fatal(err)
	}
	out := r.Execute("browser_credentials", `{"action":"fill","origin":"https://example.com","username":"ada","target":"#password"}`, tc)
	if strings.Contains(out, secret) {
		t.Fatalf("fill leaked secret: %s", out)
	}
	if strings.Contains(out, "error:") {
		t.Fatalf("fill: %s", out)
	}
	if !strings.Contains(out, `"filled": true`) && !strings.Contains(out, `"filled":true`) {
		t.Fatalf("fill result: %s", out)
	}
}

func TestBrowserCredentialsRefuseSystemProfile(t *testing.T) {
	fc := startP1FakeChrome(t)
	r := p3Registry(t, fc)
	tc := &TurnContext{SessionID: "sess-s"}
	r.GetSessionBrowserProfile = func(sessionID string) (string, error) {
		return "daily-default", nil
	}
	out := r.Execute("browser_credentials", `{"action":"list"}`, tc)
	if !strings.Contains(out, "system/attach") {
		t.Fatalf("expected refusal, got %s", out)
	}
}
