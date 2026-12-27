package session

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/tools"
)

func TestShouldResetToolChain(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * time.Second)
	stale := now.Add(-(toolChainIdleReset + time.Minute))

	if !shouldResetToolChain(false, recent, now) {
		t.Fatal("human message must reset even when the previous turn just ended")
	}
	if shouldResetToolChain(true, recent, now) {
		t.Fatal("immediate auto-continuation must not reset (0whrek7q5t)")
	}
	if !shouldResetToolChain(true, stale, now) {
		t.Fatal("continuation after idle past the threshold must reset")
	}
	if shouldResetToolChain(true, now.Add(-toolChainIdleReset), now) {
		t.Fatal("gap equal to the threshold must not reset")
	}
	if !shouldResetToolChain(true, time.Time{}, now) {
		t.Fatal("never-ended session must reset a continuation")
	}
}

func TestImmediateAutoContinueKeepsToolChainCap(t *testing.T) {
	var calls atomic.Int32
	srv := toolChainModelServer(t, &calls)
	defer srv.Close()

	r := overageRunner(srv.URL, 100000, 1000, 0)
	s := newSession("chaincap01", "t")
	hard := r.Cfg.MaxToolIters
	s.toolChain = toolChainLimit(hard)
	s.initTurnProgress(hard, 4)
	s.finalizeTurnProgress("complete", "")

	if !r.PostContinuation(s, "resume the unfinished work") {
		t.Fatal("PostContinuation rejected")
	}
	waitSessionIdle(t, s)

	if calls.Load() != 0 {
		t.Fatalf("model calls=%d, want 0: chain at cap must stop before the model", calls.Load())
	}
	if got := s.toolChainCount(); got != toolChainLimit(hard) {
		t.Fatalf("toolChain=%d, want unchanged cap %d", got, toolChainLimit(hard))
	}
	if !transcriptHas(s, "tool-row cap reached") {
		t.Fatal("expected tool-row cap stop in the transcript")
	}
}

func TestIdleContinuationResetsToolChainAndProceeds(t *testing.T) {
	var calls atomic.Int32
	srv := toolChainModelServer(t, &calls)
	defer srv.Close()

	r := overageRunner(srv.URL, 100000, 1000, 0)
	s := newSession("chaincap02", "t")
	hard := r.Cfg.MaxToolIters
	s.toolChain = toolChainLimit(hard)
	s.mu.Lock()
	s.lastTurnEndedAt = time.Now().Add(-(toolChainIdleReset + time.Minute))
	s.mu.Unlock()

	if !r.PostContinuation(s, "[cron] tick") {
		t.Fatal("PostContinuation rejected")
	}
	waitSessionIdle(t, s)

	if calls.Load() == 0 {
		t.Fatal("idle continuation at cap must reach the model after reset")
	}
	if got := s.toolChainCount(); got != 0 {
		t.Fatalf("toolChain=%d, want 0 after idle reset", got)
	}
	if transcriptHas(s, "tool-row cap reached") {
		t.Fatal("idle continuation must not stop on the inherited cap")
	}
	if !transcriptHas(s, "cron-ok") {
		t.Fatal("expected the model reply after the idle continuation")
	}
}

func TestToolChainCapCompletesParallelRound(t *testing.T) {
	// Session 0wjk29hb6x: cap stop after the first call of a 2-call round
	// left c1 unanswered; the next send 400'd on the orphaned c0 tool row.
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c0","type":"function","function":{"name":"list_files","arguments":"{}"}},{"id":"c1","type":"function","function":{"name":"list_files","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"should-not-run"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`))
	}))
	defer srv.Close()

	r := overageRunner(srv.URL, 100000, 1000, 0)
	r.Tools = &tools.Registry{Workspace: t.TempDir()}
	s := newSession("chaincap03", "t")
	hard := r.Cfg.MaxToolIters
	s.toolChain = toolChainLimit(hard) - 1
	s.history = append(s.history, model.Message{Role: "user", Content: model.ContentFromText("go")})
	s.ui = []Message{{ID: "m-user", Role: "user", Content: "go", CreatedAt: time.Now()}}
	r.runTurn(s)

	if calls.Load() != 1 {
		t.Fatalf("model calls=%d, want 1 (cap stop mid-round)", calls.Load())
	}
	if !transcriptHas(s, "tool-row cap reached") {
		t.Fatal("expected tool-row cap stop in the transcript")
	}

	s.mu.Lock()
	hist := append([]model.Message(nil), s.history...)
	s.mu.Unlock()

	var asst *model.Message
	answered := map[string]string{}
	for i := range hist {
		m := hist[i]
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			asst = &hist[i]
		}
		if m.Role == "tool" {
			answered[m.ToolCallID] = m.Content.PlainText()
		}
	}
	if asst == nil {
		t.Fatal("missing assistant tool_calls row")
	}
	if len(asst.ToolCalls) != 2 {
		t.Fatalf("assistant kept %d tool_calls, want 2", len(asst.ToolCalls))
	}
	if _, ok := answered["c0"]; !ok {
		t.Fatal("c0 missing a tool result")
	}
	c1, ok := answered["c1"]
	if !ok {
		t.Fatal("c1 missing a tool result")
	}
	if !strings.Contains(c1, "not run: tool-row cap reached") {
		t.Fatalf("c1 should be the synthetic cap row, got %q", c1)
	}
	assertToolCallInvariant(t, sanitizeToolCallHistory(hist))
}

func toolChainModelServer(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"cron-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`))
	}))
}

func waitSessionIdle(t *testing.T, s *Session) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.IsBusy() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if s.IsBusy() {
		t.Fatal("turn still busy")
	}
}

func transcriptHas(s *Session, needle string) bool {
	for _, m := range s.UIMessages() {
		if strings.Contains(m.Content, needle) {
			return true
		}
	}
	return false
}
