package continuation

import (
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/memory"
)

// Job is a scheduled session resume.
type Job struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	Prompt    string    `json:"prompt"`
	Label     string    `json:"label,omitempty"`
	FireAt    time.Time `json:"fire_at"`
	WaitTask  string    `json:"wait_for_task,omitempty"`
	Cancelled bool      `json:"cancelled"`
	Fired     bool      `json:"fired"`
	CreatedAt time.Time `json:"created_at"`
	// FiredAt / Reason: when the job became due and why (delay | task_done).
	FiredAt *time.Time `json:"fired_at,omitempty"`
	Reason  string     `json:"reason,omitempty"`
	// Outcome after firing or cancelling: started | dropped | cancelled (+ detail).
	Outcome string `json:"outcome,omitempty"`
	// Source says who scheduled this job: agent | watch | watch_boot (ADR-0041).
	Source string `json:"source,omitempty"`
	// WatchID links watch and watch_boot jobs to their watch_jobs row.
	WatchID string `json:"watch_id,omitempty"`
}

// Job sources (ADR-0041).
const (
	SourceAgent     = "agent"
	SourceWatch     = "watch"
	SourceWatchBoot = "watch_boot"
)

// FireFunc is invoked when a job should run (session may be busy — caller handles
// and reports the result with SetOutcome).
type FireFunc func(job Job)

// TaskDoneFunc reports whether a background task has finished.
type TaskDoneFunc func(taskID string) bool

// lateFireGrace is how overdue a delay-only job may be at boot and still fire.
// Older jobs are marked lost rather than waking a session with stale work.
const lateFireGrace = 24 * time.Hour

// Manager schedules delayed continuations. When a store is attached, jobs are
// written to SQLite and Reconcile restores them after a harness restart.
type Manager struct {
	mu       sync.Mutex
	jobs     map[string]*Job
	bySess   map[string]map[string]struct{}
	maxDelay time.Duration
	onFire   FireFunc
	taskDone TaskDoneFunc
	stop     chan struct{}
	store    *db.DB
	// Notify (optional) is called with the session id whenever a job is scheduled,
	// fires, changes outcome or is cancelled (live UI chips). Set before first use.
	Notify func(sessionID string)

	reconciled bool
}

func (m *Manager) notify(sessionID string) {
	if m != nil && m.Notify != nil && sessionID != "" {
		m.Notify(sessionID)
	}
}

// SetStore attaches SQLite persistence. Call before Schedule and Reconcile.
func (m *Manager) SetStore(d *db.DB) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.store = d
	m.mu.Unlock()
}

// SetOutcome records what happened when a fired job was delivered.
func (m *Manager) SetOutcome(jobID, outcome string) {
	m.mu.Lock()
	j, ok := m.jobs[jobID]
	if ok {
		j.Outcome = outcome
	}
	var cp Job
	if ok {
		cp = *j
	}
	m.mu.Unlock()
	if ok {
		m.persist(cp)
		m.notify(j.SessionID)
	}
}

// New creates a continuation manager.
func New(onFire FireFunc, taskDone TaskDoneFunc) *Manager {
	m := &Manager{
		jobs:     make(map[string]*Job),
		bySess:   make(map[string]map[string]struct{}),
		maxDelay: 24 * time.Hour,
		onFire:   onFire,
		taskDone: taskDone,
		stop:     make(chan struct{}),
	}
	go m.loop()
	return m
}

// Stop shuts down the ticker loop.
func (m *Manager) Stop() {
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
}

// Schedule creates a job. Requires delaySec > 0 and/or waitTask.
func (m *Manager) Schedule(sessionID, prompt string, delaySec int, waitTask, label string) (*Job, error) {
	return m.schedule(sessionID, prompt, delaySec, waitTask, label, SourceAgent, "")
}

// ScheduleWatch is Schedule for a watch_jobs row: the fire path reads source and
// watchID to finalize the row and render the verdict (ADR-0041 R1).
func (m *Manager) ScheduleWatch(sessionID, prompt string, delaySec int, waitTask, label, source, watchID string) (*Job, error) {
	if source != SourceWatch && source != SourceWatchBoot {
		return nil, fmt.Errorf("invalid watch source %q", source)
	}
	if watchID == "" {
		return nil, fmt.Errorf("watch id is required")
	}
	return m.schedule(sessionID, prompt, delaySec, waitTask, label, source, watchID)
}

func (m *Manager) schedule(sessionID, prompt string, delaySec int, waitTask, label, source, watchID string) (*Job, error) {
	prompt = trim(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("prompt is required")
	}
	if delaySec <= 0 && waitTask == "" {
		return nil, fmt.Errorf("require delay_sec and/or wait_for_task")
	}
	if delaySec > int(m.maxDelay.Seconds()) {
		return nil, fmt.Errorf("delay_sec exceeds max %s", m.maxDelay)
	}
	fireAt := time.Now()
	if delaySec > 0 {
		fireAt = fireAt.Add(time.Duration(delaySec) * time.Second)
	} else {
		// wait-only: poll until task done, with maxDelay ceiling
		fireAt = fireAt.Add(m.maxDelay)
	}
	id := memory.NewSessionID()
	j := &Job{
		ID:        id,
		SessionID: sessionID,
		Prompt:    prompt,
		Label:     label,
		FireAt:    fireAt,
		WaitTask:  waitTask,
		CreatedAt: time.Now(),
		Source:    source,
		WatchID:   watchID,
	}
	m.mu.Lock()
	m.jobs[id] = j
	if m.bySess[sessionID] == nil {
		m.bySess[sessionID] = make(map[string]struct{})
	}
	m.bySess[sessionID][id] = struct{}{}
	cp := *j
	m.mu.Unlock()
	m.persist(cp)
	m.notify(sessionID)
	return &cp, nil
}

// CancelSession cancels all pending jobs for a session (Q20).
func (m *Manager) CancelSession(sessionID string) {
	m.mu.Lock()
	changed := false
	var saved []Job
	for id := range m.bySess[sessionID] {
		if j, ok := m.jobs[id]; ok && !j.Fired && !j.Cancelled {
			j.Cancelled = true
			j.Outcome = "cancelled"
			saved = append(saved, *j)
			changed = true
		}
	}
	m.mu.Unlock()
	for _, j := range saved {
		m.persist(j)
	}
	if changed {
		m.notify(sessionID)
	}
}

// Cancel cancels one pending job. It reports whether the job was still pending;
// false means it already fired, was already cancelled, or does not exist.
func (m *Manager) Cancel(jobID string) bool {
	m.mu.Lock()
	j, ok := m.jobs[jobID]
	if !ok || j.Fired || j.Cancelled {
		m.mu.Unlock()
		return false
	}
	j.Cancelled = true
	j.Outcome = "cancelled"
	sid := j.SessionID
	cp := *j
	m.mu.Unlock()
	m.persist(cp)
	m.notify(sid)
	return true
}

// List pending/recent jobs for a session.
func (m *Manager) List(sessionID string) []*Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Job
	for id := range m.bySess[sessionID] {
		if j, ok := m.jobs[id]; ok {
			cp := *j
			out = append(out, &cp)
		}
	}
	return out
}

func (m *Manager) loop() {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			m.tick()
		}
	}
}

func (m *Manager) tick() {
	now := time.Now()
	var due []*Job
	m.mu.Lock()
	for _, j := range m.jobs {
		if j.Cancelled || j.Fired {
			continue
		}
		ready := false
		reason := ""
		if j.WaitTask != "" && m.taskDone != nil && m.taskDone(j.WaitTask) {
			ready, reason = true, "task_done"
		}
		// Whichever comes first: the awaited task finishing, or fire_at (the delay, or
		// the max-delay ceiling for wait-only jobs).
		if !ready && !now.Before(j.FireAt) {
			ready, reason = true, "delay"
		}
		if ready {
			j.Fired = true
			fired := now
			j.FiredAt = &fired
			j.Reason = reason
			cp := *j
			due = append(due, &cp)
		}
	}
	m.mu.Unlock()
	for _, j := range due {
		m.persist(*j)
		m.notify(j.SessionID)
		if m.onFire != nil {
			m.onFire(*j)
		}
	}
}

func (m *Manager) persist(j Job) {
	if m == nil {
		return
	}
	m.mu.Lock()
	store := m.store
	m.mu.Unlock()
	if store == nil || !store.Writable() {
		return
	}
	row := db.ContinuationJobRow{
		ID: j.ID, SessionID: j.SessionID, Prompt: j.Prompt, Label: j.Label,
		FireAt: formatJobTime(j.FireAt), WaitTask: j.WaitTask,
		Cancelled: j.Cancelled, Fired: j.Fired, CreatedAt: formatJobTime(j.CreatedAt),
		Reason: j.Reason, Outcome: j.Outcome, Source: j.Source, WatchID: j.WatchID,
	}
	if j.FiredAt != nil {
		row.FiredAt = formatJobTime(*j.FiredAt)
	}
	if err := store.UpsertContinuationJob(row); err != nil {
		log.Printf("continuation %s: persist: %v", j.ID, err)
	}
}

func (m *Manager) remember(j *Job) {
	m.jobs[j.ID] = j
	if m.bySess[j.SessionID] == nil {
		m.bySess[j.SessionID] = make(map[string]struct{})
	}
	m.bySess[j.SessionID][j.ID] = struct{}{}
}

// Reconcile loads pending jobs after a restart. Delay-only jobs that are still
// in the future stay pending. Overdue-but-recent ones fire immediately with a
// prompt that says they fired late after a harness restart. Stale delay jobs
// and every wait_for_task job (the task died with the last process) are marked
// lost. Watch-sourced leftovers are cancelled: watch.Reconcile owns those wakes.
// Repeat calls in one process do nothing.
func (m *Manager) Reconcile() (late, lost int, err error) {
	if m == nil {
		return 0, 0, nil
	}
	m.mu.Lock()
	if m.reconciled {
		m.mu.Unlock()
		return 0, 0, nil
	}
	m.reconciled = true
	store := m.store
	m.mu.Unlock()
	if store == nil || !store.Writable() {
		return 0, 0, nil
	}
	rows, err := store.ListPendingContinuationJobs()
	if err != nil {
		return 0, 0, err
	}
	now := time.Now()
	var fire []Job
	for i := range rows {
		row := rows[i]
		m.mu.Lock()
		_, live := m.jobs[row.ID]
		m.mu.Unlock()
		if live {
			continue
		}
		j := jobFromRow(row)
		switch {
		case j.Source == SourceWatch || j.Source == SourceWatchBoot:
			j.Cancelled = true
			j.Outcome = "dropped: watch reconcile owns this wake"
			m.mu.Lock()
			m.remember(j)
			m.mu.Unlock()
			m.persist(*j)
		case j.WaitTask != "":
			lost++
			m.markLost(j, now, "lost: harness restart; waited-for task is gone",
				lostWaitPrompt(j))
			fire = append(fire, m.snapshot(j.ID))
		case j.FireAt.After(now):
			m.mu.Lock()
			m.remember(j)
			m.mu.Unlock()
			m.notify(j.SessionID)
		case now.Sub(j.FireAt) <= lateFireGrace:
			late++
			j.Prompt = lateRestartPrompt(j)
			j.Fired = true
			firedAt := now
			j.FiredAt = &firedAt
			j.Reason = "delay"
			m.mu.Lock()
			m.remember(j)
			cp := *j
			m.mu.Unlock()
			m.persist(cp)
			fire = append(fire, cp)
		default:
			lost++
			m.markLost(j, now, fmt.Sprintf("lost: harness restart; continuation was overdue by %s", now.Sub(j.FireAt).Round(time.Second)), "")
		}
	}
	for _, j := range fire {
		m.notify(j.SessionID)
		if m.onFire != nil {
			m.onFire(j)
		}
	}
	return late, lost, nil
}

func (m *Manager) snapshot(id string) Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		return *j
	}
	return Job{ID: id}
}

func (m *Manager) markLost(j *Job, now time.Time, outcome, wakePrompt string) {
	j.Fired = true
	firedAt := now
	j.FiredAt = &firedAt
	j.Reason = "lost"
	j.Outcome = outcome
	if wakePrompt != "" {
		j.Prompt = wakePrompt
	}
	m.mu.Lock()
	m.remember(j)
	cp := *j
	m.mu.Unlock()
	m.persist(cp)
	m.notify(j.SessionID)
}

func lostWaitPrompt(j *Job) string {
	return fmt.Sprintf("[harness] This continuation was lost: the harness restarted and the background task %s is no longer running. The outcome is unknown; check the real state before continuing.\n\n%s",
		j.WaitTask, j.Prompt)
}

func lateRestartPrompt(j *Job) string {
	return fmt.Sprintf("[harness] This continuation fired late after a harness restart. It was due at %s.\n\n%s",
		j.FireAt.UTC().Format(time.RFC3339), j.Prompt)
}

func jobFromRow(r db.ContinuationJobRow) *Job {
	j := &Job{
		ID: r.ID, SessionID: r.SessionID, Prompt: r.Prompt, Label: r.Label,
		WaitTask: r.WaitTask, Cancelled: r.Cancelled, Fired: r.Fired,
		Reason: r.Reason, Outcome: r.Outcome, Source: r.Source, WatchID: r.WatchID,
		FireAt: parseJobTime(r.FireAt), CreatedAt: parseJobTime(r.CreatedAt),
	}
	if r.FiredAt != "" {
		t := parseJobTime(r.FiredAt)
		j.FiredAt = &t
	}
	if j.Source == "" {
		j.Source = SourceAgent
	}
	return j
}

func formatJobTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseJobTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func trim(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\n' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 {
		c := s[len(s)-1]
		if c != ' ' && c != '\n' && c != '\t' {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}
