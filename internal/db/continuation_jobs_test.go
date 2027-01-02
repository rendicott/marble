package db

import "testing"

func TestMigrateV18toV19(t *testing.T) {
	root := t.TempDir()
	d, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SQL.Exec(`DROP TABLE continuation_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SQL.Exec(`UPDATE schema_meta SET schema_version = 18 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	d.Close()

	d2, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if d2.Mode != ModeNormal {
		t.Fatalf("mode %s: %s", d2.Mode, d2.Reason)
	}
	if got := schemaVersion(t, d2); got != CurrentSchemaVersion {
		t.Fatalf("schema %d want %d", got, CurrentSchemaVersion)
	}
	var idx int
	if err := d2.SQL.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_continuation_jobs_pending'`).Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("index: %d %v", idx, err)
	}
}

func TestContinuationJobUpsertAndListPending(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	row := ContinuationJobRow{
		ID: "c1", SessionID: "s1", Prompt: "go on", FireAt: "2027-01-02T00:00:00Z",
		CreatedAt: "2027-01-01T00:00:00Z", Source: "agent",
	}
	if err := d.UpsertContinuationJob(row); err != nil {
		t.Fatal(err)
	}
	pending, err := d.ListPendingContinuationJobs()
	if err != nil || len(pending) != 1 || pending[0].ID != "c1" {
		t.Fatalf("pending %+v %v", pending, err)
	}
	row.Fired = true
	row.Reason = "delay"
	row.Outcome = "started"
	if err := d.UpsertContinuationJob(row); err != nil {
		t.Fatal(err)
	}
	pending, err = d.ListPendingContinuationJobs()
	if err != nil || len(pending) != 0 {
		t.Fatalf("fired job still pending: %+v %v", pending, err)
	}
	got, err := d.GetContinuationJob("c1")
	if err != nil || !got.Fired || got.Outcome != "started" {
		t.Fatalf("%+v %v", got, err)
	}
}
