package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rendicott/marble/internal/clerk"
	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/session"
)

func TestClerkPurgeRejectsNonPositiveDays(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	reg := session.NewRegistry(nil, nil, d, "", "")
	s := &Server{Clerk: clerk.New(d, reg, nil, nil)}

	req := httptest.NewRequest(http.MethodPost, "/api/clerk/purge", strings.NewReader(`{"days":0,"dry_run":true}`))
	w := httptest.NewRecorder()
	s.handleClerk(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/clerk/purge", strings.NewReader(`{"days":30,"dry_run":true}`))
	w = httptest.NewRecorder()
	s.handleClerk(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	var body clerk.PurgeResult
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.DryRun || body.Days != 30 {
		t.Fatalf("body %+v", body)
	}
}
