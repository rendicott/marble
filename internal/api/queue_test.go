package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rendicott/marble/internal/session"
)

func TestSessionQueueListAndCancel(t *testing.T) {
	reg, _, _ := trimRegistry(t)
	s := reg.Create("queue api")
	sBusy := s
	if !sBusy.BeginExclusive() {
		t.Fatal("could not mark session busy")
	}
	defer sBusy.EndExclusive()

	srv := &Server{Registry: reg}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+s.ID+"/messages", strings.NewReader(`{"content":"later"}`))
	srv.handleSessionSub(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("post status %d %s", w.Code, w.Body.String())
	}
	var posted map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &posted); err != nil {
		t.Fatal(err)
	}
	if posted["status"] != "queued" {
		t.Fatalf("body %s", w.Body.String())
	}
	qid, _ := posted["id"].(string)
	if qid == "" {
		t.Fatal("missing queue id")
	}

	w = httptest.NewRecorder()
	srv.handleSessionSub(w, httptest.NewRequest(http.MethodGet, "/api/sessions/"+s.ID+"/queue", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("list status %d %s", w.Code, w.Body.String())
	}
	var listed struct {
		Queue []session.QueuedMessage `json:"queue"`
		Count int                     `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Count != 1 || len(listed.Queue) != 1 || listed.Queue[0].Content != "later" {
		t.Fatalf("list %+v", listed)
	}

	w = httptest.NewRecorder()
	srv.handleSessionSub(w, httptest.NewRequest(http.MethodDelete, "/api/sessions/"+s.ID+"/queue/"+qid, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("cancel status %d %s", w.Code, w.Body.String())
	}
	if got := s.QueuedMessages(); len(got) != 0 {
		t.Fatalf("still queued %+v", got)
	}
}
