package session

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/memory"
)

func TestInfoFromDBAndLive(t *testing.T) {
	root := t.TempDir()
	sqldb, err := db.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()

	store, err := memory.New(root)
	if err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry(nil, store, sqldb, "/ws", "model-a")
	s := reg.Create("hello session")
	id := s.ID

	// log a couple events
	reg.logEvent(s, "user_message", "user", "hi", "", "", "", nil, nil, nil, nil, nil, "", "")
	tin, tout, lat := 10, 5, 100
	reg.logEvent(s, "model_call", "", "", "", "", "", &tin, &tout, nil, nil, &lat, "stop", "")

	info, err := reg.Info(id)
	if err != nil {
		t.Fatal(err)
	}
	if info.Partial || info.Source != "db" {
		t.Fatalf("source=%s partial=%v", info.Source, info.Partial)
	}
	if info.Session.Title != "hello session" {
		t.Fatalf("title %q", info.Session.Title)
	}
	if info.Session.Model != "model-a" || info.Session.Workspace != "/ws" {
		t.Fatalf("model/ws %+v", info.Session)
	}
	if info.Usage.UserMessages < 1 || info.Usage.ModelCalls < 1 {
		t.Fatalf("usage %+v", info.Usage)
	}
	if info.Session.MDPath != filepath.Join("session", id+".md") {
		t.Fatalf("md_path %s", info.Session.MDPath)
	}
	if info.Session.Busy {
		t.Fatal("expected not busy")
	}
}

func TestInfoLimpMetadataOnly(t *testing.T) {
	root := t.TempDir()
	store, err := memory.New(root)
	if err != nil {
		t.Fatal(err)
	}
	// limp db (not writable)
	limp := &db.DB{Mode: db.ModeLimp, Root: root}
	reg := NewRegistry(nil, store, limp, "/ws", "model-b")
	s := reg.Create("limp sess")
	// Create still writes markdown via store
	_ = reg.PersistSession(s)

	info, err := reg.Info(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Partial {
		t.Fatal("expected partial")
	}
	if info.Usage.EventCount != 0 || info.Usage.TokensInReported != 0 {
		t.Fatalf("fake tokens? %+v", info.Usage)
	}
	if len(info.RecentEvents) != 0 {
		t.Fatalf("expected empty timeline got %d", len(info.RecentEvents))
	}
	if info.Session.Title != "limp sess" {
		t.Fatalf("title %q", info.Session.Title)
	}
}

func TestInfoNotFound(t *testing.T) {
	reg := NewRegistry(nil, nil, nil, "", "")
	_, err := reg.Info("doesnotexist")
	if err == nil {
		t.Fatal("expected not found")
	}
}

func TestInfoClosedFromDisk(t *testing.T) {
	root := t.TempDir()
	store, err := memory.New(root)
	if err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	reg := NewRegistry(nil, store, sqldb, "/ws", "m")
	s := reg.Create("to close")
	id := s.ID
	if err := reg.Close(id); err != nil {
		t.Fatal(err)
	}
	// not live
	if _, ok := reg.Get(id); ok {
		t.Fatal("expected unloaded after close")
	}
	info, err := reg.Info(id)
	if err != nil {
		t.Fatal(err)
	}
	if info.Session.Status != "closed" {
		t.Fatalf("status %s", info.Session.Status)
	}
	if info.Session.ClosedAt == nil {
		t.Fatal("expected closed_at")
	}
	// touch UpdatedAt sanity
	_ = time.Now()
}

func TestInfoTrimNilWhenNeverTrimmed(t *testing.T) {
	root := t.TempDir()
	store, err := memory.New(root)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(nil, store, nil, "/ws", "m")
	s := reg.Create("plain")
	s.mu.Lock()
	s.appendUI(Message{ID: s.nextID("m"), Role: "user", Content: "hi", CreatedAt: time.Now()})
	s.appendUI(Message{ID: s.nextID("m"), Role: "assistant", Content: "hello", CreatedAt: time.Now()})
	s.appendUI(Message{ID: s.nextID("m"), Role: "thinking", Content: "private", CreatedAt: time.Now()})
	s.mu.Unlock()

	info, err := reg.Info(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Trim != nil {
		t.Fatalf("trim %+v", info.Trim)
	}
	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["trim"]; ok {
		t.Fatalf("json has trim key: %s", raw)
	}
}

func TestInfoTrimCountsExcludeUIOnlyRows(t *testing.T) {
	root := t.TempDir()
	store, err := memory.New(root)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(nil, store, nil, "/ws", "m")
	s := reg.Create("trimmed")
	digest := "[compacted history]\nTrimmed 1 older tool rows on 2026-12-01. Kept the last 300 messages verbatim.\n- shell_execute × 1\n"
	s.mu.Lock()
	s.appendUI(Message{ID: s.nextID("m"), Role: "user", Content: "watch", CreatedAt: time.Now()})
	s.appendUI(Message{ID: s.nextID("m"), Role: "assistant", Content: "looking", CreatedAt: time.Now()})
	s.appendUI(Message{ID: s.nextID("t"), Role: "tool", ToolName: "shell_execute", Content: "full output still here", CreatedAt: time.Now()})
	s.appendUI(Message{
		ID: s.nextID("t"), Role: "tool", ToolName: "shell_execute",
		Content: "[shell_execute exit=0 · trimmed 2026-12-01]", ModelOmit: "trim",
		ModelStub: "[shell_execute exit=0 · trimmed 2026-12-01]", CreatedAt: time.Now(),
	})
	s.appendUI(Message{ID: s.nextID("m"), Role: "thinking", Content: "not for the model", CreatedAt: time.Now()})
	s.appendUI(Message{ID: s.nextID("m"), Role: "harness", Content: digest, CreatedAt: time.Now()})
	s.mu.Unlock()

	info, err := reg.Info(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Trim == nil {
		t.Fatal("expected trim block")
	}
	tr := info.Trim
	if tr.StubbedRows != 1 {
		t.Fatalf("stubbed %d", tr.StubbedRows)
	}
	if tr.TranscriptRows != 6 || tr.VerbatimRows != 5 {
		t.Fatalf("rows transcript=%d verbatim=%d", tr.TranscriptRows, tr.VerbatimRows)
	}
	// Model rows are user+assistant+tool that the projection keeps.
	// Thinking and harness are UI-only and must not count. The stubbed tool
	// has ModelOmit "trim" and must not count either.
	wantModel := 0
	s.mu.Lock()
	for _, m := range s.ui {
		if (m.Role == "user" || m.Role == "assistant" || m.Role == "tool") && m.ModelOmit != "trim" {
			wantModel++
		}
	}
	s.mu.Unlock()
	if tr.ModelRows != wantModel {
		t.Fatalf("model rows %d want %d", tr.ModelRows, wantModel)
	}
	if tr.ModelRows != 3 {
		t.Fatalf("model rows %d want 3 (user+assistant+verbatim tool)", tr.ModelRows)
	}
	if tr.ByRole["thinking"].Rows != 1 || tr.ByRole["thinking"].ModelRows != 0 || tr.ByRole["thinking"].Stubbed != 0 {
		t.Fatalf("thinking %+v", tr.ByRole["thinking"])
	}
	if tr.ByRole["harness"].Rows != 1 || tr.ByRole["harness"].ModelRows != 0 {
		t.Fatalf("harness %+v", tr.ByRole["harness"])
	}
	if tr.ByRole["tool"].Rows != 2 || tr.ByRole["tool"].Stubbed != 1 || tr.ByRole["tool"].ModelRows != 1 {
		t.Fatalf("tool %+v", tr.ByRole["tool"])
	}
	if !tr.DigestPresent {
		t.Fatal("expected digest")
	}
	if tr.TrimmedAt != "2026-12-01" || tr.LastKeepLast != 300 {
		t.Fatalf("digest parse at=%q keep=%d", tr.TrimmedAt, tr.LastKeepLast)
	}
}

func TestInfoTrimNilWhenNotLoaded(t *testing.T) {
	reg := NewRegistry(nil, nil, nil, "/ws", "m")
	id := "diskonly01"
	reg.mu.Lock()
	reg.diskIndex[id] = memory.SessionMeta{
		ID: id, Title: "only on disk", Status: "closed", MessageCount: 12,
	}
	reg.mu.Unlock()

	info, err := reg.Info(id)
	if err != nil {
		t.Fatal(err)
	}
	if info.Session.Loaded {
		t.Fatal("expected not loaded")
	}
	if info.Trim != nil {
		t.Fatalf("trim %+v", info.Trim)
	}
	if info.Session.Title != "only on disk" || info.Session.MessageCount != 12 {
		t.Fatalf("session %+v", info.Session)
	}
}

func TestInfoDoesNotColdTrim(t *testing.T) {
	root := t.TempDir()
	sqldb, err := db.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	store, err := memory.New(filepath.Join(root, "mem"))
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(nil, store, sqldb, root, "m")
	s := reg.Create("oversized")
	s.mu.Lock()
	for i := 0; i < trimMessageThreshold+50; i++ {
		s.appendUI(Message{
			ID: s.nextID("t"), Role: "tool", ToolName: "shell_execute",
			Content: "shell_execute → body " + itoa(i), CreatedAt: time.Now(),
		})
	}
	s.mu.Unlock()
	if err := reg.PersistSession(s); err != nil {
		t.Fatal(err)
	}
	path := store.SessionPath(s.ID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	id := s.ID
	reg.mu.Lock()
	delete(reg.sessions, id)
	reg.mu.Unlock()

	info, err := reg.Info(id)
	if err != nil {
		t.Fatal(err)
	}
	if info.Trim != nil {
		t.Fatalf("untrimmed session got trim block %+v", info.Trim)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("Info rewrote session file (%d -> %d bytes)", len(before), len(after))
	}
	live, ok := reg.Get(id)
	if !ok {
		t.Fatal("expected session loaded by Info")
	}
	live.mu.Lock()
	defer live.mu.Unlock()
	for _, m := range live.ui {
		if m.ModelOmit != "" || m.ModelStub != "" {
			t.Fatalf("Info stubbed %s omit=%q", m.ID, m.ModelOmit)
		}
	}
}
