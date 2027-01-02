package session

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/model"
)

func TestSuccessfulTurnMarksProcessModelHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`))
	}))
	defer srv.Close()

	r := overageRunner(srv.URL, 100000, 1000, 0)
	r.Client.MarkUnhealthy(nil)
	if r.Client.ModelOK() {
		t.Fatal("setup")
	}
	s := newSession("healthturn1", "t")
	s.history = append(s.history, model.Message{Role: "user", Content: model.ContentFromText("hello")})
	s.ui = []Message{{ID: "m-user", Role: "user", Content: "hello", CreatedAt: time.Now()}}
	r.runTurn(s)
	if !r.Client.ModelOK() {
		t.Fatal("successful turn should mark the process model healthy")
	}
}
