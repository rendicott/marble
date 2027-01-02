package session

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/tools"
)

func fallbackChatOK(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + content + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`))
}

func fallbackFixture(t *testing.T, primary, backup http.HandlerFunc) (*Runner, *Session, *db.DB) {
	t.Helper()
	ps := httptest.NewServer(primary)
	t.Cleanup(ps.Close)
	bs := httptest.NewServer(backup)
	t.Cleanup(bs.Close)

	root := t.TempDir()
	d, err := db.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	now := db.UTCNow()
	row := db.ModelCatalogRow{
		ID: "backup", DisplayName: "Backup", Model: "backup-m", Kind: "chat",
		BaseURL: bs.URL, APIKeyEnv: "none",
		ContextLimit: 100000, MaxOutput: 1000, CapTools: true, Enabled: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.ValidateModelCatalog(&row, 512); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertModelCatalog(row); err != nil {
		t.Fatal(err)
	}
	if err := d.SetModelFallbackChain([]string{"backup"}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		BaseURL:                  ps.URL,
		Model:                    "primary-m",
		ContextLimit:             100000,
		MaxOutput:                1000,
		ContextWarnRatio:         2,
		ContextAutoCompactRatio:  2,
		ContextAutoCompactRounds: 99,
		MaxToolIters:             4,
		ToolRoundSoft:            4,
		HardWall:                 time.Minute,
		ModelTimeout:             time.Minute,
	}
	r := &Runner{
		Cfg:    cfg,
		Client: model.New(ps.URL, cfg.Model, cfg.MaxOutput, "", time.Minute),
	}
	reg := NewRegistry(r, nil, d, root, cfg.Model)
	r.Reg = reg
	s := newSession("fbturn1", "t")
	s.history = append(s.history, model.Message{Role: "user", Content: model.ContentFromText("hello")})
	s.ui = []Message{{ID: "m-user", Role: "user", Content: "hello", CreatedAt: time.Now()}}
	return r, s, d
}

func assistantText(s *Session) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.ui) - 1; i >= 0; i-- {
		if s.ui[i].Role == "assistant" {
			return s.ui[i].Content
		}
	}
	return ""
}

func advisoryJoined(s *Session) string {
	var b strings.Builder
	for _, st := range s.Progress().Steps {
		if st.Kind == "advisory" {
			b.WriteString(st.Detail)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func TestFallbackSucceedsOnSecondModel(t *testing.T) {
	var primaryHits, backupHits atomic.Int32
	r, s, _ := fallbackFixture(t,
		func(w http.ResponseWriter, req *http.Request) {
			primaryHits.Add(1)
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
		},
		func(w http.ResponseWriter, req *http.Request) {
			backupHits.Add(1)
			body, _ := io.ReadAll(req.Body)
			var cr model.ChatRequest
			_ = json.Unmarshal(body, &cr)
			if cr.Model != "backup-m" {
				t.Errorf("backup got model %q", cr.Model)
			}
			fallbackChatOK(w, "from-backup")
		},
	)
	r.runTurn(s)
	if got := assistantText(s); got != "from-backup" {
		t.Fatalf("assistant %q phase %s", got, s.Progress().Phase)
	}
	if primaryHits.Load() != 1 {
		t.Fatalf("primary hits %d", primaryHits.Load())
	}
	if backupHits.Load() != 1 {
		t.Fatalf("backup hits %d", backupHits.Load())
	}
	adv := advisoryJoined(s)
	if !strings.Contains(adv, "model fallback:") || !strings.Contains(adv, "backup") {
		t.Fatalf("missing fallback advisory: %q", adv)
	}
	if !r.Client.ModelOK() {
		t.Fatal("successful fallback turn should still mark process model healthy")
	}
}

func TestFallbackChainExhaustedReturnsOriginalError(t *testing.T) {
	r, s, _ := fallbackFixture(t,
		func(w http.ResponseWriter, req *http.Request) {
			http.Error(w, "primary-down", http.StatusBadGateway)
		},
		func(w http.ResponseWriter, req *http.Request) {
			http.Error(w, "backup-down", http.StatusServiceUnavailable)
		},
	)
	r.runTurn(s)
	got := assistantText(s)
	if !strings.Contains(got, "primary-down") && !strings.Contains(strings.ToLower(got), "502") {
		t.Fatalf("want original primary error, got %q", got)
	}
	if strings.Contains(got, "backup-down") {
		t.Fatalf("exhausted chain should keep original error, got %q", got)
	}
}

func TestNoFallbackOnSuccessfulCall(t *testing.T) {
	var backupHits atomic.Int32
	r, s, _ := fallbackFixture(t,
		func(w http.ResponseWriter, req *http.Request) {
			fallbackChatOK(w, "from-primary")
		},
		func(w http.ResponseWriter, req *http.Request) {
			backupHits.Add(1)
			fallbackChatOK(w, "from-backup")
		},
	)
	r.runTurn(s)
	if got := assistantText(s); got != "from-primary" {
		t.Fatalf("assistant %q", got)
	}
	if backupHits.Load() != 0 {
		t.Fatalf("backup should not be called on success, hits %d", backupHits.Load())
	}
	if strings.Contains(advisoryJoined(s), "model fallback:") {
		t.Fatalf("unexpected fallback advisory: %q", advisoryJoined(s))
	}
}

func TestNoFallbackOnUserContentError(t *testing.T) {
	var backupHits atomic.Int32
	r, s, _ := fallbackFixture(t,
		func(w http.ResponseWriter, req *http.Request) {
			http.Error(w, "invalid temperature", http.StatusBadRequest)
		},
		func(w http.ResponseWriter, req *http.Request) {
			backupHits.Add(1)
			fallbackChatOK(w, "from-backup")
		},
	)
	r.runTurn(s)
	if backupHits.Load() != 0 {
		t.Fatalf("400 content error must not fall back, hits %d", backupHits.Load())
	}
}

func TestHealthSkipStartsOnFallback(t *testing.T) {
	var primaryHits, backupHits atomic.Int32
	r, s, _ := fallbackFixture(t,
		func(w http.ResponseWriter, req *http.Request) {
			primaryHits.Add(1)
			fallbackChatOK(w, "from-primary")
		},
		func(w http.ResponseWriter, req *http.Request) {
			backupHits.Add(1)
			fallbackChatOK(w, "from-backup")
		},
	)
	r.Client.MarkUnhealthy(nil)
	r.runTurn(s)
	if got := assistantText(s); got != "from-backup" {
		t.Fatalf("assistant %q", got)
	}
	if primaryHits.Load() != 0 {
		t.Fatalf("unhealthy primary should be skipped, hits %d", primaryHits.Load())
	}
	if backupHits.Load() != 1 {
		t.Fatalf("backup hits %d", backupHits.Load())
	}
}

func TestFallbackRememberedForRestOfTurn(t *testing.T) {
	var primaryHits, backupHits atomic.Int32
	r, s, _ := fallbackFixture(t,
		func(w http.ResponseWriter, req *http.Request) {
			primaryHits.Add(1)
			http.Error(w, "gone", http.StatusNotFound)
		},
		func(w http.ResponseWriter, req *http.Request) {
			n := backupHits.Add(1)
			if n == 1 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_context_usage","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
				return
			}
			fallbackChatOK(w, "done-after-tool")
		},
	)
	r.Tools = &tools.Registry{}
	r.runTurn(s)
	if got := assistantText(s); got != "done-after-tool" {
		t.Fatalf("assistant %q", got)
	}
	if primaryHits.Load() != 1 {
		t.Fatalf("primary should fail once and not be retried later in the turn, hits %d", primaryHits.Load())
	}
	if backupHits.Load() != 2 {
		t.Fatalf("backup should serve the rest of the turn, hits %d", backupHits.Load())
	}
}

func TestSessionFallbackChainOverrideRoundTrip(t *testing.T) {
	root := t.TempDir()
	d, err := db.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	now := db.UTCNow()
	row := db.ModelCatalogRow{
		ID: "backup", DisplayName: "Backup", Model: "backup-m", Kind: "chat",
		ContextLimit: 10000, MaxOutput: 1000, CapTools: true, Enabled: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.ValidateModelCatalog(&row, 512); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertModelCatalog(row); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Cfg: config.Config{Model: "proc", BaseURL: "http://127.0.0.1:9/v1", ContextLimit: 8000, MaxOutput: 500}}
	reg := NewRegistry(runner, nil, d, root, "proc")
	runner.Reg = reg
	s := reg.Create("t")
	if _, err := reg.SetSessionFallbackChain(s.ID, []string{"backup"}, false); err != nil {
		t.Fatal(err)
	}
	if !s.FallbackChainSet || len(s.FallbackChain) != 1 || s.FallbackChain[0] != "backup" {
		t.Fatalf("override %+v set=%v", s.FallbackChain, s.FallbackChainSet)
	}
	if _, err := reg.SetSessionFallbackChain(s.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	if s.FallbackChainSet {
		t.Fatal("inherit should clear override")
	}
}
