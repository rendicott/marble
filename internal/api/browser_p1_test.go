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
