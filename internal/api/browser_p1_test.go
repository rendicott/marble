package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/browser"
	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/tools"
)

func TestConfirmPageWorksWithoutPeerHub(t *testing.T) {
	store := tools.NewConfirmStore()
	store.Put(tools.HarnessConfirm{
		ID: "abc123", SessionID: "sess", Prompt: "profile marble\nhttps://accounts.google.com",
		Risk: "auth", Source: "browser_handoff",
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute),
	})
	s := &Server{
		Tools:   &tools.Registry{Confirms: store},
		PeerHub: nil,
		Mux:     http.NewServeMux(),
	}
	s.Mux.HandleFunc("/confirm/", s.handleConfirmPage)

	req := httptest.NewRequest(http.MethodGet, "/confirm/abc123", nil)
	rr := httptest.NewRecorder()
	s.handleConfirmPage(rr, req)
	if rr.Code != 200 {
		t.Fatalf("GET status %d body %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "accounts.google.com") {
		t.Fatalf("GET body missing prompt: %s", rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "Peer hub unavailable") {
		t.Fatal("PeerHub nil must still render harness confirm")
	}

	form := url.Values{"accept": {"1"}}
	req = httptest.NewRequest(http.MethodPost, "/confirm/abc123", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	s.handleConfirmPage(rr, req)
	if rr.Code != 200 {
		t.Fatalf("POST status %d body %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "Accepted") {
		t.Fatalf("POST body: %s", rr.Body.String())
	}
	if store.Get("abc123") != nil {
		t.Fatal("confirm should be resolved")
	}
}

func TestBrowserSettingsPUTRoundTrip(t *testing.T) {
	mem := t.TempDir()
	path := filepath.Join(mem, "browser.json")
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	mgr := browser.NewManager(mem, cfg)
	mgr.SetConfigPath(path)
	s := &Server{
		Cfg:     config.Config{Memory: mem},
		Tools:   &tools.Registry{Browser: mgr},
		Browser: mgr,
	}

	body := browser.DefaultConfig()
	body.Enabled = true
	body.Headless = true
	body.CDPPort = 0
	body.DefaultProfile = "marble"
	body.AllowedOrigins = []string{"example.com"}
	raw, _ := json.Marshal(body)

	req := httptest.NewRequest(http.MethodPut, "/api/settings/browser", bytes.NewReader(raw))
	rr := httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("PUT %d %s", rr.Code, rr.Body.String())
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(disk), `"headless": true`) {
		t.Fatalf("browser.json not written: %s", disk)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/settings/browser", nil)
	rr = httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("GET %d %s", rr.Code, rr.Body.String())
	}
	var got map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	cfgMap, _ := got["config"].(map[string]interface{})
	if cfgMap["headless"] != true {
		t.Fatalf("round-trip config %+v", cfgMap)
	}
}

func TestBrowserSettingsDefaultProfilePUT(t *testing.T) {
	mem := t.TempDir()
	path := filepath.Join(mem, "browser.json")
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	if err := browser.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	mgr := browser.NewManager(mem, cfg)
	mgr.SetConfigPath(path)
	s := &Server{
		Cfg:     config.Config{Memory: mem},
		Tools:   &tools.Registry{Browser: mgr},
		Browser: mgr,
	}

	req := httptest.NewRequest(http.MethodPut, "/api/settings/browser", bytes.NewReader([]byte(`{"default_profile":"daily-default"}`)))
	rr := httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("PUT %d %s", rr.Code, rr.Body.String())
	}
	if mgr.ConfigSnapshot().DefaultProfile != "daily-default" {
		t.Fatalf("live default %q", mgr.ConfigSnapshot().DefaultProfile)
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(disk), `"default_profile": "daily-default"`) {
		t.Fatalf("browser.json: %s", disk)
	}

	req = httptest.NewRequest(http.MethodPut, "/api/settings/browser", bytes.NewReader([]byte(`{"default_profile":"ghost"}`)))
	rr = httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 400 {
		t.Fatalf("unknown name PUT %d %s", rr.Code, rr.Body.String())
	}
	if mgr.ConfigSnapshot().DefaultProfile != "daily-default" {
		t.Fatalf("unknown name mutated default to %q", mgr.ConfigSnapshot().DefaultProfile)
	}
}

func TestBrowserLogoutActionSystemRefusal(t *testing.T) {
	mem := t.TempDir()
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	mgr := browser.NewManager(mem, cfg)
	s := &Server{
		Cfg:     config.Config{Memory: mem},
		Tools:   &tools.Registry{Browser: mgr},
		Browser: mgr,
	}
	req := httptest.NewRequest(http.MethodPost, "/api/settings/browser", bytes.NewReader([]byte(`{"action":"logout","profile":"daily-default"}`)))
	rr := httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 400 {
		t.Fatalf("POST %d %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "operator's own Chrome") {
		t.Fatalf("body %s", rr.Body.String())
	}
}

func TestBrowserOpenLoginAcceptsEmail(t *testing.T) {
	mem := t.TempDir()
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	mgr := browser.NewManager(mem, cfg)
	mgr.Disabled = true
	s := &Server{
		Cfg:     config.Config{Memory: mem},
		Tools:   &tools.Registry{Browser: mgr},
		Browser: mgr,
	}
	req := httptest.NewRequest(http.MethodPost, "/api/settings/browser", bytes.NewReader([]byte(`{"action":"open_login","profile":"marble","email":"op@example.com"}`)))
	rr := httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 400 {
		t.Fatalf("POST %d %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "action must be probe or open_login") {
		t.Fatalf("email field should not break open_login: %s", rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "browser disabled") {
		t.Fatalf("expected disabled manager after decoding email: %s", rr.Body.String())
	}
}

func TestBrowserSettingsGETProfileStatus(t *testing.T) {
	mem := t.TempDir()
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	mgr := browser.NewManager(mem, cfg)
	s := &Server{
		Cfg:     config.Config{Memory: mem},
		Tools:   &tools.Registry{Browser: mgr},
		Browser: mgr,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/settings/browser", nil)
	rr := httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("GET %d %s", rr.Code, rr.Body.String())
	}
	var got map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	ps, _ := got["profile_status"].(map[string]interface{})
	if ps == nil {
		t.Fatalf("missing profile_status: %s", rr.Body.String())
	}
	marble, _ := ps["marble"].(map[string]interface{})
	if marble == nil {
		t.Fatalf("missing marble status: %v", ps)
	}
	if marble["exists"] != false {
		t.Fatalf("uncreated managed dir should be exists=false: %v", marble)
	}
	if marble["cdp_capable"] != true {
		t.Fatalf("managed must be cdp_capable: %v", marble)
	}
	if _, ok := marble["signed_in_accounts"]; ok {
		t.Fatalf("missing Preferences must omit accounts: %v", marble)
	}
	daily, _ := ps["daily-default"].(map[string]interface{})
	if daily["cdp_capable"] != false {
		t.Fatalf("system without attach_endpoint must not be cdp_capable: %v", daily)
	}

	dir := browser.ManagedProfileDir(mem, "marble")
	prof := filepath.Join(dir, "Default")
	if err := os.MkdirAll(prof, 0o700); err != nil {
		t.Fatal(err)
	}
	prefs := []byte(`{"account_info":[{"email":"op@example.com"}],"cookies":"SECRETCOOKIEVALUE"}`)
	if err := os.WriteFile(filepath.Join(prof, "Preferences"), prefs, 0o600); err != nil {
		t.Fatal(err)
	}
	rr = httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("GET after create %d %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "SECRETCOOKIEVALUE") {
		t.Fatalf("cookie leaked: %s", rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	ps, _ = got["profile_status"].(map[string]interface{})
	marble, _ = ps["marble"].(map[string]interface{})
	if marble["exists"] != true {
		t.Fatalf("created profile should exist: %v", marble)
	}
	accounts, _ := marble["signed_in_accounts"].([]interface{})
	if len(accounts) != 1 || accounts[0] != "op@example.com" {
		t.Fatalf("accounts %v", marble["signed_in_accounts"])
	}
}

func TestBrowserSettingsGETDiscoveryNotFound(t *testing.T) {
	mem := t.TempDir()
	cfg := browser.DefaultConfig()
	mgr := browser.NewManager(mem, cfg)
	mgr.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	mgr.Stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	s := &Server{
		Cfg:     config.Config{Memory: mem},
		Tools:   &tools.Registry{Browser: mgr},
		Browser: mgr,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/settings/browser", nil)
	rr := httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("GET %d %s", rr.Code, rr.Body.String())
	}
	var got map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	disc, _ := got["discovery"].(map[string]interface{})
	if disc == nil {
		t.Fatalf("missing discovery: %s", rr.Body.String())
	}
	if disc["found"] != false {
		t.Fatalf("discovery.found=%v want false", disc["found"])
	}
	searched, _ := disc["searched"].([]interface{})
	if len(searched) < 2 {
		t.Fatalf("searched=%v", searched)
	}
	cands := browser.DiscoveryCandidates("", nil)
	if len(searched) != len(cands) {
		t.Fatalf("searched %d want %d from DiscoveryCandidates", len(searched), len(cands))
	}
	var targets []string
	for i, raw := range searched {
		hit, _ := raw.(map[string]interface{})
		if hit["kind"] != cands[i].Kind || hit["target"] != cands[i].Location {
			t.Fatalf("searched[%d]=%v want kind=%s target=%s", i, hit, cands[i].Kind, cands[i].Location)
		}
		if hit["found_here"] != "" && hit["found_here"] != nil {
			t.Fatalf("found_here should be empty: %v", hit)
		}
		targets = append(targets, cands[i].Location)
	}

	_, err := browser.DiscoverBinary("", mgr.LookPath, mgr.Stat)
	if err == nil {
		t.Fatal("expected discovery error")
	}
	msg := err.Error()
	hits := 0
	for _, loc := range targets {
		if strings.Contains(msg, loc) {
			hits++
		}
	}
	if hits < 2 {
		t.Fatalf("error text must contain at least two candidate locations, got %d in %q", hits, msg)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/settings/browser", bytes.NewReader([]byte(`{"action":"probe"}`)))
	rr = httptest.NewRecorder()
	s.handleBrowserSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("probe %d %s", rr.Code, rr.Body.String())
	}
	var probe map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &probe); err != nil {
		t.Fatal(err)
	}
	if probe["error"] != msg {
		t.Fatalf("probe error %v want %q", probe["error"], msg)
	}
}
