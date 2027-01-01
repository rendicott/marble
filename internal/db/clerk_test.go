package db

import (
	"database/sql"
	"testing"
	"time"
)

func TestListStaleSessions(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	now := time.Now().UTC()
	old := now.AddDate(0, 0, -40).Format(time.RFC3339)
	recent := now.AddDate(0, 0, -2).Format(time.RFC3339)
	closedOld := now.AddDate(0, 0, -45).Format(time.RFC3339)

	mustUpsert := func(id, status, updated string, closed string) {
		t.Helper()
		row := SessionRow{
			ID: id, Title: id, Status: status,
			CreatedAt: old, UpdatedAt: updated,
			MDPath: "session/" + id + ".md",
		}
		if closed != "" {
			row.ClosedAt = sql.NullString{String: closed, Valid: true}
		}
		if err := d.UpsertSession(row); err != nil {
			t.Fatal(err)
		}
	}

	mustUpsert("closedstale1", "closed", closedOld, closedOld)
	mustUpsert("closedfresh1", "closed", recent, recent)
	mustUpsert("activestale1", "active", old, "")
	mustUpsert("idleclock001", "closed", recent, recent) // updated recently, idle_since old
	if err := d.UpsertClerkState(ClerkStateRow{
		SessionID: "idleclock001",
		IdleSince: sql.NullString{String: old, Valid: true},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := d.ListStaleSessions(0, false); err == nil {
		t.Fatal("days <= 0 should be rejected")
	}

	closedOnly, err := d.ListStaleSessions(30, false)
	if err != nil {
		t.Fatal(err)
	}
	got := idsOfStale(closedOnly)
	if !containsID(got, "closedstale1") || !containsID(got, "idleclock001") {
		t.Fatalf("closed stale missing: %v", got)
	}
	if containsID(got, "closedfresh1") || containsID(got, "activestale1") {
		t.Fatalf("unexpected closed-only hits: %v", got)
	}

	withActive, err := d.ListStaleSessions(30, true)
	if err != nil {
		t.Fatal(err)
	}
	got = idsOfStale(withActive)
	if !containsID(got, "activestale1") || !containsID(got, "closedstale1") {
		t.Fatalf("includeActive missing: %v", got)
	}
	if containsID(got, "closedfresh1") {
		t.Fatalf("fresh closed should not be stale: %v", got)
	}

	if err := d.DeleteSessionsByID([]string{"closedstale1"}); err != nil {
		t.Fatal(err)
	}
	left, err := d.ListSessions(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range left {
		if s.ID == "closedstale1" {
			t.Fatal("deleted session still listed")
		}
	}
	st, err := d.GetClerkState("closedstale1")
	if err != nil {
		t.Fatal(err)
	}
	if st != nil {
		t.Fatal("clerk state should be gone")
	}
}

func idsOfStale(rows []StaleSession) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func containsID(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}
