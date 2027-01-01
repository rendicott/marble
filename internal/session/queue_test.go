package session

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBusyUserMessageQueuesAndDrainsInOrder(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var prompts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		last := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				last = req.Messages[i].Content
				break
			}
		}
		mu.Lock()
		n := len(prompts)
		prompts = append(prompts, last)
		mu.Unlock()
		if n == 0 {
			close(started)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`))
	}))
	defer srv.Close()

	r := overageRunner(srv.URL, 100000, 1000, 0)
	s := newSession("queueusr01", "t")
	if !r.PostUserMessage(s, "first", nil) {
		t.Fatal("first message rejected")
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first turn did not start")
	}
	if !r.PostUserMessage(s, "second", nil) {
		t.Fatal("busy message should queue")
	}
	if !r.PostContinuation(s, "resume later") {
		t.Fatal("busy continuation should queue")
	}
	got := s.QueuedMessages()
	if len(got) != 2 {
		t.Fatalf("queued=%d want 2: %+v", len(got), got)
	}
	if got[0].Content != "second" || !got[0].Cancelable {
		t.Fatalf("first queued %+v", got[0])
	}
	if !strings.Contains(got[1].Content, "resume later") || got[1].Cancelable {
		t.Fatalf("continuation queued %+v", got[1])
	}
	if err := s.CancelQueued(got[1].ID); err == nil {
		t.Fatal("continuation cancel should fail")
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(prompts)
		mu.Unlock()
		if n >= 3 && !s.IsBusy() && len(s.QueuedMessages()) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotPrompts := append([]string(nil), prompts...)
	mu.Unlock()
	if len(gotPrompts) < 3 {
		t.Fatalf("model calls=%d prompts=%v", len(gotPrompts), gotPrompts)
	}
	if gotPrompts[0] != "first" || gotPrompts[1] != "second" || !strings.Contains(gotPrompts[2], "resume later") {
		t.Fatalf("order %v", gotPrompts)
	}
}

func TestCancelQueuedUserMessage(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`))
	}))
	defer srv.Close()

	r := overageRunner(srv.URL, 100000, 1000, 0)
	s := newSession("queuecan01", "t")
	if !r.PostUserMessage(s, "hold", nil) {
		t.Fatal("first rejected")
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not start")
	}
	if !r.PostUserMessage(s, "drop me", nil) {
		t.Fatal("queue failed")
	}
	items := s.QueuedMessages()
	if len(items) != 1 {
		t.Fatalf("queued=%d", len(items))
	}
	if err := s.CancelQueued(items[0].ID); err != nil {
		t.Fatal(err)
	}
	if len(s.QueuedMessages()) != 0 {
		t.Fatal("cancel left a queued message")
	}
	close(release)
	waitSessionIdle(t, s)
	if transcriptHas(s, "drop me") {
		t.Fatal("cancelled message was submitted")
	}
}
