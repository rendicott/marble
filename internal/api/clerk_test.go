package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestClerkPurgeIncludeActiveDryRun(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	reg := session.NewRegistry(nil, nil, d, "", "")
	s := &Server{Clerk: clerk.New(d, reg, nil, nil)}

	old := time.Now().UTC().AddDate(0, 0, -40).Format(time.RFC3339)
	if err := d.UpsertSession(db.SessionRow{
		ID: "idleactive1", Title: "old active idle", Status: "active",
		CreatedAt: old, UpdatedAt: old,
		MDPath: "session/idleactive1.md",
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/clerk/purge", strings.NewReader(`{"days":30,"dry_run":true}`))
	w := httptest.NewRecorder()
	s.handleClerk(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("closed-only status %d body %s", w.Code, w.Body.String())
	}
	var closedOnly clerk.PurgeResult
	if err := json.Unmarshal(w.Body.Bytes(), &closedOnly); err != nil {
		t.Fatal(err)
	}
	if closedOnly.Count != 0 || len(closedOnly.IDs) != 0 {
		t.Fatalf("closed-only should skip active idle session: %+v", closedOnly)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/clerk/purge", strings.NewReader(`{"days":30,"dry_run":true,"include_active":true}`))
	w = httptest.NewRecorder()
	s.handleClerk(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("include_active status %d body %s", w.Code, w.Body.String())
	}
	var body clerk.PurgeResult
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.DryRun || body.Days != 30 {
		t.Fatalf("body %+v", body)
	}
	if body.Count == 0 || len(body.IDs) == 0 {
		t.Fatalf("expected non-zero count/ids for active idle session: %+v", body)
	}
	found := false
	for _, id := range body.IDs {
		if id == "idleactive1" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("active idle session missing from ids: %+v", body)
	}
}
