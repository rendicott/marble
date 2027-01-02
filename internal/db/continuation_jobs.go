package db

import (
	"database/sql"
	"fmt"
)

// ContinuationJobRow is one continuation_jobs row. Empty strings are SQL NULL.
type ContinuationJobRow struct {
	ID        string
	SessionID string
	Prompt    string
	Label     string
	FireAt    string
	WaitTask  string
	Cancelled bool
	Fired     bool
	CreatedAt string
	FiredAt   string
	Reason    string
	Outcome   string
	Source    string
	WatchID   string
}

func (d *DB) migrateV18toV19() error {
	if d.SQL == nil {
		return fmt.Errorf("no database")
	}
	tx, err := d.SQL.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS continuation_jobs (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			prompt TEXT NOT NULL,
			label TEXT,
			fire_at TEXT NOT NULL,
			wait_task TEXT,
			cancelled INTEGER NOT NULL DEFAULT 0,
			fired INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			fired_at TEXT,
			reason TEXT,
			outcome TEXT,
			source TEXT,
			watch_id TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_continuation_jobs_session ON continuation_jobs(session_id)`,
		`CREATE INDEX IF NOT EXISTS idx_continuation_jobs_pending ON continuation_jobs(fired, cancelled)`,
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return fmt.Errorf("migrate v19: %w", err)
		}
	}
	if _, err := tx.Exec(`UPDATE schema_meta SET schema_version = 19, updated_at = ? WHERE id = 1`, UTCNow()); err != nil {
		return fmt.Errorf("migrate v19: %w", err)
	}
	return tx.Commit()
}

const continuationJobColumns = `id, session_id, prompt, label, fire_at, wait_task, cancelled, fired,
  created_at, fired_at, reason, outcome, source, watch_id`

func scanContinuationJob(row interface{ Scan(dest ...any) error }) (*ContinuationJobRow, error) {
	var j ContinuationJobRow
	var label, wait, firedAt, reason, outcome, source, watchID sql.NullString
	var cancelled, fired int
	if err := row.Scan(&j.ID, &j.SessionID, &j.Prompt, &label, &j.FireAt, &wait,
		&cancelled, &fired, &j.CreatedAt, &firedAt, &reason, &outcome, &source, &watchID); err != nil {
		return nil, err
	}
	j.Label, j.WaitTask = label.String, wait.String
	j.Cancelled, j.Fired = cancelled != 0, fired != 0
	j.FiredAt, j.Reason, j.Outcome = firedAt.String, reason.String, outcome.String
	j.Source, j.WatchID = source.String, watchID.String
	return &j, nil
}

// UpsertContinuationJob inserts or replaces a continuation row.
func (d *DB) UpsertContinuationJob(j ContinuationJobRow) error {
	if !d.Writable() {
		return fmt.Errorf("database not writable")
	}
	_, err := d.SQL.Exec(`INSERT INTO continuation_jobs (
  id, session_id, prompt, label, fire_at, wait_task, cancelled, fired,
  created_at, fired_at, reason, outcome, source, watch_id
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  session_id = excluded.session_id,
  prompt = excluded.prompt,
  label = excluded.label,
  fire_at = excluded.fire_at,
  wait_task = excluded.wait_task,
  cancelled = excluded.cancelled,
  fired = excluded.fired,
  created_at = excluded.created_at,
  fired_at = excluded.fired_at,
  reason = excluded.reason,
  outcome = excluded.outcome,
  source = excluded.source,
  watch_id = excluded.watch_id`,
		j.ID, j.SessionID, j.Prompt, nullStr(j.Label), j.FireAt, nullStr(j.WaitTask),
		boolInt(j.Cancelled), boolInt(j.Fired), j.CreatedAt, nullStr(j.FiredAt),
		nullStr(j.Reason), nullStr(j.Outcome), nullStr(j.Source), nullStr(j.WatchID))
	return err
}

// GetContinuationJob returns one row; sql.ErrNoRows when it does not exist.
func (d *DB) GetContinuationJob(id string) (*ContinuationJobRow, error) {
	if !d.Writable() {
		return nil, fmt.Errorf("database not writable")
	}
	return scanContinuationJob(d.SQL.QueryRow(`SELECT `+continuationJobColumns+` FROM continuation_jobs WHERE id = ?`, id))
}

// ListPendingContinuationJobs returns jobs that have not fired or been cancelled.
func (d *DB) ListPendingContinuationJobs() ([]ContinuationJobRow, error) {
	if !d.Writable() {
		return nil, fmt.Errorf("database not writable")
	}
	rows, err := d.SQL.Query(`SELECT ` + continuationJobColumns + ` FROM continuation_jobs
WHERE fired = 0 AND cancelled = 0 ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ContinuationJobRow
	for rows.Next() {
		j, err := scanContinuationJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}
