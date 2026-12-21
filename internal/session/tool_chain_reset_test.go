package session

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
