package session

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/memory"
)

// bigSession builds a session that looks like the 0whrek7q5t shape: a handful of
// human turns around thousands of shell_execute tool rows.
func bigSession(t *testing.T, toolRows int) (*Registry, *Session) {
	t.Helper()
	root := t.TempDir()
	d, err := db.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	store, err := memory.New(root + "/mem")
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(&Runner{Cfg: config.Config{Model: "proc"}}, store, d, root, "proc")
	s := reg.Create("runaway poll")

	body := strings.Repeat("x", 400)
	s.mu.Lock()
	s.appendUI(Message{ID: s.nextID("m"), Role: "user", Content: "watch CI", CreatedAt: time.Now()})
	for i := 0; i < toolRows; i++ {
		s.appendUI(Message{
			ID: s.nextID("t"), Role: "tool", ToolName: "shell_execute",
			ToolCallID: "call_" + itoa(i), Content: "shell_execute → " + body,
			CreatedAt: time.Now(),
		})
	}
	s.appendUI(Message{ID: s.nextID("m"), Role: "assistant", Content: "done", CreatedAt: time.Now()})
	s.mu.Unlock()
	return reg, s
}

func TestTrimDryRunReportsWithoutMutating(t *testing.T) {
	reg, s := bigSession(t, 3000)
	before, _ := s.transcriptSize()

	res, err := reg.Trim(s.ID, TrimOpts{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.BeforeCount != before {
		t.Fatalf("BeforeCount %d want %d", res.BeforeCount, before)
	}
	if res.AfterBytes >= res.BeforeBytes {
		t.Fatalf("dry run claims no byte win: %d -> %d", res.BeforeBytes, res.AfterBytes)
	}
	// One digest row is appended on a real trim; the dry run must not mutate.
	after, afterBytes := s.transcriptSize()
	if after != before || afterBytes != res.BeforeBytes {
		t.Fatalf("dry run mutated transcript: %d/%d -> %d/%d", before, res.BeforeBytes, after, afterBytes)
	}
	s.mu.Lock()
	for _, m := range s.ui {
		if m.ModelStub != "" || m.ModelOmit != "" {
			s.mu.Unlock()
			t.Fatal("dry run left stub markers on a row")
		}
	}
	s.mu.Unlock()
}

func TestTrimStubsOldToolRowsAndKeepsTailVerbatim(t *testing.T) {
	const keep = 40
	reg, s := bigSession(t, 3000)
	s.mu.Lock()
	ids := make([]string, 0, len(s.ui))
	for _, m := range s.ui {
		ids = append(ids, m.ID)
	}
	s.mu.Unlock()

	res, err := reg.Trim(s.ID, TrimOpts{KeepLast: keep})
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "trimmed" {
		t.Fatalf("action %q want trimmed", res.Action)
	}
	if res.AfterBytes >= res.BeforeBytes {
		t.Fatalf("no byte win: %d -> %d", res.BeforeBytes, res.AfterBytes)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// Trim stubs rows in place and appends exactly one harness digest row.
	if len(s.ui) != len(ids)+1 {
		t.Fatalf("row count %d want %d (in-place stub + 1 digest)", len(s.ui), len(ids)+1)
	}
	for i, id := range ids {
		if s.ui[i].ID != id {
			t.Fatalf("id at %d changed %q -> %q", i, id, s.ui[i].ID)
		}
	}
	if s.ui[len(s.ui)-1].Role != "harness" {
		t.Fatalf("digest row role %q want harness", s.ui[len(s.ui)-1].Role)
	}
	// Tail stays verbatim.
	for _, m := range s.ui[len(s.ui)-1-keep : len(s.ui)-1] {
		if m.ModelStub != "" {
			t.Fatalf("tail row %s was stubbed", m.ID)
		}
	}
	// Old tool rows are stubbed and out of the model projection.
	for _, m := range s.ui[:len(s.ui)-1-keep] {
		if m.Role != "tool" {
			continue
		}
		if m.ModelStub == "" {
			t.Fatalf("old tool row %s not stubbed", m.ID)
		}
		if len(m.ModelStub) > 200 {
			t.Fatalf("stub too long to help: %d bytes", len(m.ModelStub))
		}
	}
	// The UI body is replaced by the stub — that is what shrinks the payload
	// the API marshals on every poll. Full text survives only in the archive
	// (see TestTrimArchivePreservesOriginalBodies), so the archive is load-bearing.
	if len(s.ui[1].Content) > 200 {
		t.Fatalf("trimmed UI body still %d bytes; stub did not land", len(s.ui[1].Content))
	}
}

func TestTrimArchivePreservesOriginalBodies(t *testing.T) {
	reg, s := bigSession(t, 3000)
	s.mu.Lock()
	want := s.ui[1].Content
	wantID := s.ui[1].ID
	s.mu.Unlock()

	if _, err := reg.Trim(s.ID, TrimOpts{}); err != nil {
		t.Fatal(err)
	}
	abs, err := reg.archiveAbs(s.ID, "backups/trim/"+s.ID)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(abs)
	if err != nil {
		t.Fatalf("no archive written: %v", err)
	}
	if len(ents) == 0 {
		t.Fatal("empty archive dir")
	}
	blob, err := os.ReadFile(abs + "/" + ents[0].Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blob), wantID) || !strings.Contains(string(blob), want[:80]) {
		t.Fatal("archive does not contain the original tool body")
	}
}

func TestTrimIdempotentAndBelowThresholdNoops(t *testing.T) {
	reg, s := bigSession(t, 3000)
	if _, err := reg.Trim(s.ID, TrimOpts{}); err != nil {
		t.Fatal(err)
	}
	res, err := reg.Trim(s.ID, TrimOpts{})
	if err != nil {
		t.Fatal(err)
	}
	// A digest row is appended at the end and must not consume a keep-window
	// slot. If it did, start would slide forward by 1 each pass, one more row
	// would fall out and get stubbed, earning a new digest row — and since trim
	// keeps rows in place the session never drops below the size threshold, so
	// it would re-trim and grow by a row on every open.
	if res.StubbedMessages != 0 {
		t.Fatalf("second trim stubbed %d rows; keep window slid", res.StubbedMessages)
	}
	if res.Action != "noop" {
		t.Fatalf("second trim action %q want noop", res.Action)
	}
	s.mu.Lock()
	countAfterTwo := len(s.ui)
	s.mu.Unlock()

	// Ten more passes must not add a single row.
	for i := 0; i < 10; i++ {
		if _, err := reg.Trim(s.ID, TrimOpts{}); err != nil {
			t.Fatalf("trim pass %d: %v", i+3, err)
		}
	}
	s.mu.Lock()
	countAfterTwelve := len(s.ui)
	s.mu.Unlock()
	if countAfterTwelve != countAfterTwo {
		t.Fatalf("repeated trim grew the transcript %d -> %d rows (ratchet)",
			countAfterTwo, countAfterTwelve)
	}

	small := reg.Create("small")
	small.mu.Lock()
	small.appendUI(Message{ID: small.nextID("m"), Role: "user", Content: "hi", CreatedAt: time.Now()})
	small.mu.Unlock()
	r2, err := reg.Trim(small.ID, TrimOpts{Auto: true})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Action != "noop" {
		t.Fatalf("auto trim under threshold: action %q", r2.Action)
	}
}

func TestTrimSurvivesReloadRoundTrip(t *testing.T) {
	reg, s := bigSession(t, 2500)
	s.mu.Lock()
	wantIDs := make([]string, 0, len(s.ui))
	for _, m := range s.ui {
		wantIDs = append(wantIDs, m.ID)
	}
	s.mu.Unlock()

	if _, err := reg.Trim(s.ID, TrimOpts{KeepLast: 30}); err != nil {
		t.Fatal(err)
	}
	if err := reg.PersistSession(s); err != nil {
		t.Fatal(err)
	}
	doc, err := reg.store.ReadSession(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	back := newSession(doc.ID, doc.Title)
	back.LoadFromDoc(doc)

	if len(back.ui) != len(wantIDs)+1 {
		t.Fatalf("reload row count %d -> %d want %d", len(wantIDs), len(back.ui), len(wantIDs)+1)
	}
	for i, id := range wantIDs {
		if back.ui[i].ID != id {
			t.Fatalf("id stability broken at %d: %q -> %q", i, id, back.ui[i].ID)
		}
	}
	stubbed := 0
	for _, m := range back.ui {
		if m.ModelStub != "" {
			stubbed++
		}
	}
	if stubbed == 0 {
		t.Fatal("trim markers did not survive reload")
	}
	// Exactly one leading system message, and the compact block lives there.
	nSys := 0
	for _, m := range back.history {
		if m.Role == "system" {
			nSys++
		}
	}
	if nSys != 1 {
		t.Fatalf("system messages %d want 1", nSys)
	}
}

func TestToolChainCapSpansAutoContinue(t *testing.T) {
	// The cap must exceed one MaxToolIters budget (auto-continue restarts that
	// budget) but still be finite, which is what let 0whrek7q5t reach 14k rows.
	if got := toolChainLimit(200); got <= 200 {
		t.Fatalf("limit %d does not exceed a single budget", got)
	}
	if !stopForToolChain(toolChainLimit(200), 200) {
		t.Fatal("should stop at the limit")
	}
	if stopForToolChain(0, 200) {
		t.Fatal("zero chain must not stop")
	}
}

func TestUIMessagesWindowPages(t *testing.T) {
	_, s := bigSession(t, 100)
	page, total, hasMore, ok := s.UIMessagesWindow(10, "")
	if !ok {
		t.Fatal("not ok")
	}
	if total != 102 {
		t.Fatalf("total %d", total)
	}
	if len(page) != 10 {
		t.Fatalf("page %d want 10", len(page))
	}
	if !hasMore {
		t.Fatal("hasMore false with 92 older rows")
	}
	// Walk backwards by id and confirm no gaps or repeats.
	seen := map[string]bool{}
	cur := ""
	for {
		p, _, more, ok := s.UIMessagesWindow(25, cur)
		if !ok {
			t.Fatal("bad before id")
		}
		for _, m := range p {
			if seen[m.ID] {
				t.Fatalf("repeat across pages: %s", m.ID)
			}
			seen[m.ID] = true
		}
		if !more || len(p) == 0 {
			break
		}
		cur = p[0].ID
	}
	if len(seen) != total {
		t.Fatalf("paged %d of %d", len(seen), total)
	}
	if _, _, _, ok := s.UIMessagesWindow(10, "nope"); ok {
		t.Fatal("unknown before id should not be ok")
	}
}

func TestEnsureLoadedAutoTrimsColdOversized(t *testing.T) {
	root := t.TempDir()
	d, err := db.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	store, err := memory.New(root + "/mem")
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(&Runner{Cfg: config.Config{Model: "proc"}}, store, d, root, "proc")
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	write := func(id, status string, n int) {
		t.Helper()
		msgs := make([]memory.TranscriptMessage, n)
		for i := 0; i < n; i++ {
			msgs[i] = memory.TranscriptMessage{
				ID:         fmt.Sprintf("t%04d", i),
				Role:       "tool",
				ToolName:   "shell_execute",
				ToolCallID: fmt.Sprintf("c%04d", i),
				Content:    "shell_execute → exit=0\n" + strings.Repeat("x", 40),
				CreatedAt:  now.Add(time.Duration(i) * time.Second),
			}
		}
		doc := &memory.SessionDoc{
			SessionMeta: memory.SessionMeta{
				ID: id, Title: id, Status: status, Kind: "user", CreatedAt: now, UpdatedAt: now,
			},
			Messages: msgs,
		}
		if err := store.WriteSession(doc); err != nil {
			t.Fatal(err)
		}
	}

	const big = 2000
	write("trimcold1", "active", big)
	s, err := reg.EnsureLoaded("trimcold1")
	if err != nil {
		t.Fatal(err)
	}
	if s.IsBusy() {
		t.Fatal("cold trim left the session busy")
	}
	n, _ := s.transcriptSize()
	if n != big+1 {
		t.Fatalf("cold trim rows %d want %d", n, big+1)
	}
	ui := s.UIMessages()
	if ui[len(ui)-1].Role != "harness" {
		t.Fatalf("last role %s", ui[len(ui)-1].Role)
	}
	if ui[0].ModelOmit != "trim" || ui[0].Content == "" {
		t.Fatalf("first row not stubbed: omit=%q content=%q", ui[0].ModelOmit, ui[0].Content)
	}

	write("trimclose", "closed", big)
	before, err := os.ReadFile(store.SessionPath("trimclose"))
	if err != nil {
		t.Fatal(err)
	}
	closed, err := reg.EnsureLoaded("trimclose")
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(store.SessionPath("trimclose"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("closed session was trimmed")
	}
	if got, _ := closed.transcriptSize(); got != big {
		t.Fatalf("closed rows %d", got)
	}

	write("trimsmall", "active", 3)
	before, err = os.ReadFile(store.SessionPath("trimsmall"))
	if err != nil {
		t.Fatal(err)
	}
	small, err := reg.EnsureLoaded("trimsmall")
	if err != nil {
		t.Fatal(err)
	}
	after, err = os.ReadFile(store.SessionPath("trimsmall"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("small session was rewritten")
	}
	if small.IsBusy() {
		t.Fatal("small session took the turn lock")
	}
	if got, _ := small.transcriptSize(); got != 3 {
		t.Fatalf("small rows %d", got)
	}
}
