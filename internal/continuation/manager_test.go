package continuation

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/db"
)

type recorder struct {
	mu     sync.Mutex
	fired  []Job
	notify []string
}

func (r *recorder) onFire(j Job) {
	r.mu.Lock()
	r.fired = append(r.fired, j)
	r.mu.Unlock()
}

func (r *recorder) onNotify(sid string) {
	r.mu.Lock()
	r.notify = append(r.notify, sid)
	r.mu.Unlock()
}

func (r *recorder) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.fired), len(r.notify)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDelayFireRecordsReasonAndNotifies(t *testing.T) {
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	m.Notify = rec.onNotify
	j, err := m.Schedule("s1", "go on", 1, "", "next step")
	if err != nil {
		t.Fatal(err)
	}
	if _, n := rec.counts(); n != 1 {
		t.Fatalf("schedule should notify once, got %d", n)
	}
	waitFor(t, func() bool { f, _ := rec.counts(); return f == 1 })
	got := m.List("s1")[0]
	if !got.Fired || got.FiredAt == nil || got.Reason != "delay" || got.ID != j.ID {
		t.Fatalf("%+v", got)
	}
	m.SetOutcome(j.ID, "started")
	if m.List("s1")[0].Outcome != "started" {
		t.Fatal("outcome not recorded")
	}
	if _, n := rec.counts(); n < 3 {
		t.Fatalf("schedule, fire and outcome should each notify; got %d", n)
	}
}

func TestWaitTaskFiresOnTaskDone(t *testing.T) {
	rec := &recorder{}
	var mu sync.Mutex
	done := false
	m := New(rec.onFire, func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return id == "agent-1" && done
	})
	defer m.Stop()
	if _, err := m.Schedule("s1", "check result", 0, "agent-1", ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if f, _ := rec.counts(); f != 0 {
		t.Fatal("fired before the task finished")
	}
	mu.Lock()
	done = true
	mu.Unlock()
	waitFor(t, func() bool { f, _ := rec.counts(); return f == 1 })
	if r := m.List("s1")[0].Reason; r != "task_done" {
		t.Fatalf("reason %q", r)
	}
}

func TestCancelSessionMarksOutcome(t *testing.T) {
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	m.Notify = rec.onNotify
	if _, err := m.Schedule("s1", "later", 3600, "", ""); err != nil {
		t.Fatal(err)
	}
	m.CancelSession("s1")
	got := m.List("s1")[0]
	if !got.Cancelled || got.Outcome != "cancelled" {
		t.Fatalf("%+v", got)
	}
	_, before := rec.counts()
	m.CancelSession("s1") // nothing left to cancel → no extra notify
	if _, after := rec.counts(); after != before {
		t.Fatal("no-op cancel should not notify")
	}
}

func TestScheduleDefaultsToAgentSource(t *testing.T) {
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	j, err := m.Schedule("s1", "later", 3600, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if j.Source != SourceAgent || j.WatchID != "" {
		t.Fatalf("%+v", j)
	}
}

func TestScheduleWatchCarriesSourceAndWatchID(t *testing.T) {
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	if _, err := m.ScheduleWatch("s1", "p", 3600, "", "", SourceAgent, "w_1"); err == nil {
		t.Fatal("agent is not a watch source")
	}
	if _, err := m.ScheduleWatch("s1", "p", 3600, "", "", SourceWatch, ""); err == nil {
		t.Fatal("watch id is required")
	}
	j, err := m.ScheduleWatch("s1", "p", 1, "", "lbl", SourceWatchBoot, "w_1")
	if err != nil {
		t.Fatal(err)
	}
	if j.Source != SourceWatchBoot || j.WatchID != "w_1" {
		t.Fatalf("%+v", j)
	}
	waitFor(t, func() bool { f, _ := rec.counts(); return f == 1 })
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if got := rec.fired[0]; got.Source != SourceWatchBoot || got.WatchID != "w_1" {
		t.Fatalf("fired job lost its link: %+v", got)
	}
}

func TestCancelSingleJob(t *testing.T) {
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	a, err := m.Schedule("s1", "a", 1, "", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Schedule("s1", "b", 3600, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Cancel(a.ID) {
		t.Fatal("pending job should cancel")
	}
	if m.Cancel(a.ID) || m.Cancel("nope") {
		t.Fatal("repeat or unknown cancel should report false")
	}
	time.Sleep(1600 * time.Millisecond)
	if f, _ := rec.counts(); f != 0 {
		t.Fatal("cancelled job fired")
	}
	for _, j := range m.List("s1") {
		if j.ID == b.ID && j.Cancelled {
			t.Fatal("cancel touched a sibling job")
		}
	}
}

func openContDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestPersistReloadKeepsFutureJob(t *testing.T) {
	d := openContDB(t)
	rec := &recorder{}
	m := New(rec.onFire, nil)
	m.SetStore(d)
	j, err := m.Schedule("s1", "later", 3600, "", "hold")
	if err != nil {
		t.Fatal(err)
	}
	m.Stop()

	rec2 := &recorder{}
	m2 := New(rec2.onFire, nil)
	defer m2.Stop()
	m2.SetStore(d)
	late, lost, err := m2.Reconcile()
	if err != nil || late != 0 || lost != 0 {
		t.Fatalf("late=%d lost=%d err=%v", late, lost, err)
	}
	got := m2.List("s1")
	if len(got) != 1 || got[0].ID != j.ID || got[0].Fired || got[0].Prompt != "later" {
		t.Fatalf("%+v", got)
	}
	time.Sleep(600 * time.Millisecond)
	if f, _ := rec2.counts(); f != 0 {
		t.Fatal("future job fired on reload")
	}
}

func TestReconcileLateDelayFiresWithRestartPrompt(t *testing.T) {
	d := openContDB(t)
	due := time.Now().Add(-2 * time.Minute)
	if err := d.UpsertContinuationJob(db.ContinuationJobRow{
		ID: "late1", SessionID: "s1", Prompt: "finish the report", Label: "rpt",
		FireAt: due.UTC().Format(time.RFC3339Nano), CreatedAt: due.Add(-time.Hour).UTC().Format(time.RFC3339Nano),
		Source: SourceAgent,
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	m.SetStore(d)
	late, lost, err := m.Reconcile()
	if err != nil || late != 1 || lost != 0 {
		t.Fatalf("late=%d lost=%d err=%v", late, lost, err)
	}
	waitFor(t, func() bool { f, _ := rec.counts(); return f == 1 })
	rec.mu.Lock()
	got := rec.fired[0]
	rec.mu.Unlock()
	if !strings.Contains(got.Prompt, "fired late after a harness restart") {
		t.Fatalf("prompt %q", got.Prompt)
	}
	if !strings.Contains(got.Prompt, "finish the report") {
		t.Fatalf("original prompt missing: %q", got.Prompt)
	}
	listed := m.List("s1")[0]
	if !listed.Fired || listed.Reason != "delay" {
		t.Fatalf("%+v", listed)
	}
}

func TestReconcileStaleDelayMarkedLost(t *testing.T) {
	d := openContDB(t)
	due := time.Now().Add(-48 * time.Hour)
	if err := d.UpsertContinuationJob(db.ContinuationJobRow{
		ID: "stale1", SessionID: "s1", Prompt: "old work",
		FireAt: due.UTC().Format(time.RFC3339Nano), CreatedAt: due.Add(-time.Hour).UTC().Format(time.RFC3339Nano),
		Source: SourceAgent,
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	m.SetStore(d)
	late, lost, err := m.Reconcile()
	if err != nil || late != 0 || lost != 1 {
		t.Fatalf("late=%d lost=%d err=%v", late, lost, err)
	}
	time.Sleep(600 * time.Millisecond)
	if f, _ := rec.counts(); f != 0 {
		t.Fatal("stale job should not fire")
	}
	got := m.List("s1")[0]
	if !got.Fired || got.Reason != "lost" || !strings.Contains(got.Outcome, "lost: harness restart") {
		t.Fatalf("%+v", got)
	}
	row, err := d.GetContinuationJob("stale1")
	if err != nil || !row.Fired || !strings.Contains(row.Outcome, "overdue") {
		t.Fatalf("%+v %v", row, err)
	}
}

func TestReconcileWaitTaskMarkedLostAndWakes(t *testing.T) {
	d := openContDB(t)
	if err := d.UpsertContinuationJob(db.ContinuationJobRow{
		ID: "wait1", SessionID: "s1", Prompt: "check the agent",
		FireAt:   time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
		WaitTask: "agent-9", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Source: SourceAgent,
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	m := New(rec.onFire, func(string) bool { return false })
	defer m.Stop()
	m.SetStore(d)
	late, lost, err := m.Reconcile()
	if err != nil || late != 0 || lost != 1 {
		t.Fatalf("late=%d lost=%d err=%v", late, lost, err)
	}
	waitFor(t, func() bool { f, _ := rec.counts(); return f == 1 })
	rec.mu.Lock()
	got := rec.fired[0]
	rec.mu.Unlock()
	if !strings.Contains(got.Prompt, "background task agent-9 is no longer running") {
		t.Fatalf("prompt %q", got.Prompt)
	}
	if !strings.Contains(got.Prompt, "check the agent") {
		t.Fatalf("original prompt missing: %q", got.Prompt)
	}
	listed := m.List("s1")[0]
	if listed.Reason != "lost" || !strings.Contains(listed.Outcome, "task is gone") {
		t.Fatalf("%+v", listed)
	}
}

func TestReconcileSkipsWatchLeftovers(t *testing.T) {
	d := openContDB(t)
	if err := d.UpsertContinuationJob(db.ContinuationJobRow{
		ID: "wjob", SessionID: "s1", Prompt: "watch wake",
		FireAt:   time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano),
		WaitTask: "bg-1", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Source: SourceWatch, WatchID: "w_1",
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	m.SetStore(d)
	if _, _, err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	if f, _ := rec.counts(); f != 0 {
		t.Fatal("watch leftover continuation fired")
	}
	row, err := d.GetContinuationJob("wjob")
	if err != nil || !row.Cancelled {
		t.Fatalf("%+v %v", row, err)
	}
}

func TestNoRestartFireSemanticsUnchanged(t *testing.T) {
	d := openContDB(t)
	rec := &recorder{}
	m := New(rec.onFire, nil)
	defer m.Stop()
	m.SetStore(d)
	if _, _, err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Schedule("s1", "go on", 1, "", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { f, _ := rec.counts(); return f == 1 })
	rec.mu.Lock()
	got := rec.fired[0]
	rec.mu.Unlock()
	if got.Prompt != "go on" || got.Reason != "delay" {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(got.Prompt, "harness restart") {
		t.Fatal("live fire should keep the original prompt")
	}
}
