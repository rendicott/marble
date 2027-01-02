package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestProbeFallsBackToChatWhenModelsHangs(t *testing.T) {
	var chatHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			<-r.Context().Done()
		case "/v1/chat/completions":
			chatHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(srv.URL+"/v1", "m", 16, "", 0)
	c.ProbeTimeout = 40 * time.Millisecond
	if err := c.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.ModelOK() {
		t.Fatal("chat fallback should keep the model ok")
	}
	if chatHits.Load() == 0 {
		t.Fatal("expected chat fallback")
	}
}

func TestProbeUnhealthyWhenModelsAndChatFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer srv.Close()
	c := New(srv.URL+"/v1", "m", 16, "", 0)
	if err := c.Probe(context.Background()); err == nil {
		t.Fatal("expected probe failure")
	}
	if c.ModelOK() {
		t.Fatal("dead gateway should be unhealthy")
	}
	if c.LastHealthError() == "" {
		t.Fatal("expected recorded error")
	}
}

func TestChatSuccessMarksHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message":       map[string]string{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
		})
	}))
	defer srv.Close()
	c := New(srv.URL+"/v1", "m", 16, "", 0)
	c.MarkUnhealthy(context.DeadlineExceeded)
	if c.ModelOK() {
		t.Fatal("setup")
	}
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Content: ContentFromText("hi")}}, nil); err != nil {
		t.Fatal(err)
	}
	if !c.ModelOK() {
		t.Fatal("successful chat should mark healthy")
	}
}
