package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/memory"
	"github.com/rendicott/marble/internal/session"
)

func TestTrimDryRunAndGetDoNotTouchFile(t *testing.T) {
	reg, store, d, id := trimHTTPFixture(t)
	path := store.SessionPath(id)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: reg}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/trim", strings.NewReader(`{"dry_run":true,"keep_last":4}`))
	s.handleSessionSub(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["dry_run"] != true || body["action"] != "trimmed" {
		t.Fatalf("body %s", w.Body.String())
	}
	if _, ok := body["archive"]; ok {
		t.Fatalf("dry run included archive: %s", w.Body.String())
	}
	if _, ok := body["event_seq"]; ok {
		t.Fatalf("dry run included event_seq: %s", w.Body.String())
	}
	if body["before_count"] == nil || body["after_count"] == nil || body["before_bytes"] == nil || body["after_bytes"] == nil {
		t.Fatalf("missing counts %s", w.Body.String())
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"/trim", nil)
	s.handleSessionSub(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("get %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["dry_run"] != true {
		t.Fatalf("get body %s", w.Body.String())
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(st2.ModTime()) || string(before) != string(after) {
		t.Fatal("dry run changed the session file")
	}
	if _, err := os.Stat(filepath.Join(store.Root, "backups", "trim", id)); !os.IsNotExist(err) {
		t.Fatal("dry run wrote an archive")
	}
	var n int
	if err := d.SQL.QueryRow(`SELECT COUNT(*) FROM session_events WHERE session_id=? AND kind='trim'`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("dry run wrote %d events", n)
	}
	live, _ := reg.Get(id)
	if live.IsBusy() || live.Progress().Active {
		t.Fatal("dry run started a turn")
	}
}

func TestTrimApplyArchivesAndBusy(t *testing.T) {
	reg, store, d, id := trimHTTPFixture(t)
	live, _ := reg.EnsureLoaded(id)
	beforeN := len(live.UIMessages())
	s := &Server{Registry: reg}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/trim", strings.NewReader(`{"keep_last":4}`))
	s.handleSessionSub(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["action"] != "trimmed" {
		t.Fatalf("body %s", w.Body.String())
	}
	if int(body["after_count"].(float64)) != int(body["before_count"].(float64))+1 {
		t.Fatalf("counts %s", w.Body.String())
	}
	archive, _ := body["archive"].(string)
	if archive == "" || !strings.HasPrefix(archive, "backups/trim/"+id+"/") {
		t.Fatalf("archive %q", archive)
	}
	if _, ok := body["event_seq"]; !ok {
		t.Fatalf("missing event_seq %s", w.Body.String())
	}
	abs := filepath.Join(store.Root, filepath.FromSlash(archive))
	archived, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	adoc, err := memory.DecodeSession(string(archived))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range adoc.Messages {
		if m.ModelOmit != "" || m.ModelStub != "" {
			t.Fatal("archive is not the pre-image")
		}
	}
	live, _ = reg.Get(id)
	if live.IsBusy() || live.Progress().Active {
		t.Fatal("trim started or left a turn")
	}
	msgs := live.UIMessages()
	if len(msgs) != beforeN+1 {
		t.Fatalf("messages %d want %d", len(msgs), beforeN+1)
	}
	if msgs[len(msgs)-1].Role != "harness" {
		t.Fatalf("last role %s", msgs[len(msgs)-1].Role)
	}
	stubbed := 0
	for _, m := range msgs[:beforeN] {
		if m.ModelOmit == "trim" {
			if m.ModelStub == "" || m.Content != m.ModelStub {
				t.Fatalf("stub row %+v", m)
			}
			stubbed++
		}
	}
	if stubbed == 0 {
		t.Fatal("expected stubbed tool rows")
	}
	var n int
	if err := d.SQL.QueryRow(`SELECT COUNT(*) FROM session_events WHERE session_id=? AND kind='trim'`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("events %d", n)
	}

	// Default keep_last covers the whole short transcript, so a repeat is a noop.
	// The same small keep_last is not a noop: the digest row shifts the window.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/trim", strings.NewReader(`{}`))
	s.handleSessionSub(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("second status %d %s", w.Code, w.Body.String())
	}
	body = map[string]interface{}{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["action"] != "noop" {
		t.Fatalf("second body %s", w.Body.String())
	}
	if arch, _ := body["archive"].(string); arch != "" {
		t.Fatalf("noop archive %q", arch)
	}
	if len(live.UIMessages()) != beforeN+1 {
		t.Fatalf("noop added messages: %d", len(live.UIMessages()))
	}

	if !live.BeginExclusive() {
		t.Fatal("could not take the turn lock")
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/trim", strings.NewReader(`{"keep_last":4}`))
	s.handleSessionSub(w, req)
	live.EndExclusive()
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "session busy") {
		t.Fatalf("busy status %d %s", w.Code, w.Body.String())
	}
}

func TestTrimClosedMissingAndBadBody(t *testing.T) {
	reg, store, _, _ := trimHTTPFixture(t)
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	closed := &memory.SessionDoc{
		SessionMeta: memory.SessionMeta{
			ID: "trimclose1", Title: "c", Status: "closed", CreatedAt: now, UpdatedAt: now,
		},
		Messages: []memory.TranscriptMessage{{ID: "m", Role: "user", Content: "hi", CreatedAt: now}},
	}
	if err := store.WriteSession(closed); err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: reg}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/trimclose1/trim", strings.NewReader(`{}`))
	s.handleSessionSub(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session is closed") {
		t.Fatalf("closed %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sessions/missing01/trim", strings.NewReader(`{}`))
	s.handleSessionSub(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sessions/trimclose1/trim", strings.NewReader(`{"dry_run":`))
	s.handleSessionSub(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad json") {
		t.Fatalf("bad json %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/sessions/trimclose1/trim", nil)
	s.handleSessionSub(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("put %d", w.Code)
	}
}

func TestSessionGETUnparameterizedAndPageWalk(t *testing.T) {
	reg, id := pageHTTPFixture(t, 10)
	s := &Server{Registry: reg}

	full := getSessionJSON(t, s, "/api/sessions/"+id)
	for _, k := range []string{"total", "has_more"} {
		if _, ok := full[k]; ok {
			t.Fatalf("unparameterized response has %s: %v", k, full[k])
		}
	}
	for _, k := range []string{"session", "messages", "model_effective"} {
		if _, ok := full[k]; !ok {
			t.Fatalf("missing %s", k)
		}
	}
	sum := full["session"].(map[string]interface{})
	if int(sum["message_count"].(float64)) != 10 {
		t.Fatalf("message_count %v", sum["message_count"])
	}
	msgs := full["messages"].([]interface{})
	if len(msgs) != 10 {
		t.Fatalf("messages %d", len(msgs))
	}
	want := make([]string, len(msgs))
	for i, raw := range msgs {
		want[i] = raw.(map[string]interface{})["id"].(string)
	}

	// A page that happens to be the whole transcript still advertises pagination.
	whole := getSessionJSON(t, s, "/api/sessions/"+id+"?limit=10")
	if _, ok := whole["total"]; !ok {
		t.Fatal("limit response omitted total")
	}
	if whole["has_more"] != false {
		t.Fatalf("has_more %v", whole["has_more"])
	}
	if int(whole["session"].(map[string]interface{})["message_count"].(float64)) != 10 {
		t.Fatal("page changed message_count")
	}

	var got []string
	before := ""
	for pages := 0; pages < 20; pages++ {
		u := "/api/sessions/" + id + "?limit=3"
		if before != "" {
			u += "&before=" + before
		}
		body := getSessionJSON(t, s, u)
		if int(body["total"].(float64)) != 10 {
			t.Fatalf("total %v", body["total"])
		}
		if int(body["session"].(map[string]interface{})["message_count"].(float64)) != 10 {
			t.Fatal("message_count is the page length")
		}
		page := body["messages"].([]interface{})
		ids := make([]string, len(page))
		for i, raw := range page {
			ids[i] = raw.(map[string]interface{})["id"].(string)
		}
		got = append(ids, got...)
		if body["has_more"] != true {
			break
		}
		if len(ids) == 0 {
			t.Fatal("empty page with has_more")
		}
		before = ids[0]
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("walk %v want %v", got, want)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"?limit=0", nil)
	s.handleSessionSub(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad limit") {
		t.Fatalf("limit %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"?before=missing", nil)
	s.handleSessionSub(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "before not found") {
		t.Fatalf("before %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"?before=", nil)
	s.handleSessionSub(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad before") {
		t.Fatalf("empty before %d %s", w.Code, w.Body.String())
	}
}

func getSessionJSON(t *testing.T, s *Server, url string) map[string]interface{} {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, url, nil)
	s.handleSessionSub(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("%s status %d %s", url, w.Code, w.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func trimHTTPFixture(t *testing.T) (*session.Registry, *memory.Store, *db.DB, string) {
	t.Helper()
	reg, store, d := trimRegistry(t)
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	id := "trimhttp01"
	msgs := []memory.TranscriptMessage{{
		ID: "u0", Role: "user", Content: "watch the poll", CreatedAt: now,
	}}
	for i := 0; i < 12; i++ {
		msgs = append(msgs, memory.TranscriptMessage{
			ID:         "t" + string(rune('a'+i)),
			Role:       "tool",
			ToolName:   "shell_execute",
			ToolCallID: "call_" + string(rune('a'+i)),
			Content:    "shell_execute → exit=0\n" + strings.Repeat("abcd", 80),
			CreatedAt:  now.Add(time.Duration(i+1) * time.Minute),
		})
	}
	msgs = append(msgs, memory.TranscriptMessage{
		ID: "a0", Role: "assistant", Content: "done", CreatedAt: now.Add(time.Hour),
	})
	doc := &memory.SessionDoc{
		SessionMeta: memory.SessionMeta{
			ID: id, Title: "trim", Status: "active", Kind: "user", CreatedAt: now, UpdatedAt: now,
		},
		Messages: msgs,
	}
	if err := store.WriteSession(doc); err != nil {
		t.Fatal(err)
	}
	return reg, store, d, id
}

func pageHTTPFixture(t *testing.T, n int) (*session.Registry, string) {
	t.Helper()
	reg, store, _ := trimRegistry(t)
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	id := "pagehttp01"
	msgs := make([]memory.TranscriptMessage, n)
	for i := 0; i < n; i++ {
		msgs[i] = memory.TranscriptMessage{
			ID:        "p" + string(rune('a'+i)),
			Role:      "user",
			Content:   "row " + string(rune('a'+i)),
			CreatedAt: now.Add(time.Duration(i) * time.Minute),
		}
	}
	doc := &memory.SessionDoc{
		SessionMeta: memory.SessionMeta{
			ID: id, Title: "page", Status: "active", Kind: "user", CreatedAt: now, UpdatedAt: now,
		},
		Messages: msgs,
	}
	if err := store.WriteSession(doc); err != nil {
		t.Fatal(err)
	}
	return reg, id
}

func trimRegistry(t *testing.T) (*session.Registry, *memory.Store, *db.DB) {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store, err := memory.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	runner := &session.Runner{Cfg: config.Config{
		Model:          "m",
		BaseURL:        "http://127.0.0.1:9/v1",
		ContextLimit:   20000,
		MaxOutput:      1024,
		ContextReserve: 0,
	}}
	reg := session.NewRegistry(runner, store, d, dir, "m")
	runner.Reg = reg
	return reg, store, d
}

// A cold oversized session must not be trimmed by a preview. Registry.Trim and
// the generic subroute load both go through EnsureLoadedNoTrim, so the only path
// that cold-open trims is a real session open (GET /api/sessions/{id}).
func TestTrimPreviewDoesNotColdOpenTrim(t *testing.T) {
	dir := t.TempDir()
	d, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	store, err := memory.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	id := "coldtrim1"
	msgs := []memory.TranscriptMessage{{ID: "u0", Role: "user", Content: "watch CI", CreatedAt: now}}
	for i := 0; i < 2400; i++ {
		msgs = append(msgs, memory.TranscriptMessage{
			ID: "t" + strconv.Itoa(i), Role: "tool", ToolName: "shell_execute",
			ToolCallID: "c" + strconv.Itoa(i),
			Content:    "shell_execute \u2192 exit=0 " + strings.Repeat("x", 200),
			CreatedAt:  now,
		})
	}
	doc := &memory.SessionDoc{
		SessionMeta: memory.SessionMeta{ID: id, Title: "cold", Status: "active", Kind: "user", CreatedAt: now, UpdatedAt: now},
		Messages:    msgs,
	}
	if err := store.WriteSession(doc); err != nil {
		t.Fatal(err)
	}
	path := store.SessionPath(id)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Registry A: preview only. Must not touch the file.
	regA := session.NewRegistry(&session.Runner{Cfg: config.Config{Model: "m"}}, store, d, dir, "m")
	sA := &Server{Registry: regA}
	w := httptest.NewRecorder()
	sA.handleSessionSub(w, httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"/trim", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("preview status %d %s", w.Code, w.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["dry_run"] != true {
		t.Fatalf("preview body %s", w.Body.String())
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("GET preview mutated the session file: %d -> %d bytes", len(before), len(after))
	}
	if _, err := os.Stat(filepath.Join(store.Root, "backups", "trim", id)); !os.IsNotExist(err) {
		t.Fatal("GET preview wrote a trim archive")
	}

	// Registry B over the same store: a real open must collapse it once.
	regB := session.NewRegistry(&session.Runner{Cfg: config.Config{Model: "m"}}, store, d, dir, "m")
	sB := &Server{Registry: regB}
	w = httptest.NewRecorder()
	sB.handleSessionSub(w, httptest.NewRequest(http.MethodGet, "/api/sessions/"+id, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("open status %d", w.Code)
	}
	afterOpen, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterOpen) >= len(before) {
		t.Fatalf("cold open did not trim: %d -> %d bytes", len(before), len(afterOpen))
	}
}

// Pagination exists to shrink what the browser marshals per poll. Correctness
// alone would pass with a 10-row fixture, so pin the actual payload win: a tail
// page must be far smaller than the full transcript for the same session.
// 1200 rows stays under trimMessageThreshold so this measures pagination only.
func TestSessionGETPageIsMateriallySmallerThanFull(t *testing.T) {
	reg, id := pageHTTPFixture(t, 1200)
	s := &Server{Registry: reg}

	full := rawSessionGET(t, s, "/api/sessions/"+id)
	page := rawSessionGET(t, s, "/api/sessions/"+id+"?limit=50")

	if len(page) >= len(full)/4 {
		t.Fatalf("page not materially smaller than full: %d vs %d bytes (%.1fx)",
			len(page), len(full), float64(len(full))/float64(len(page)))
	}
	var body map[string]interface{}
	if err := json.Unmarshal(page, &body); err != nil {
		t.Fatal(err)
	}
	if int(body["total"].(float64)) != 1200 {
		t.Fatalf("total %v want 1200", body["total"])
	}
	if len(body["messages"].([]interface{})) != 50 {
		t.Fatalf("page length %v", len(body["messages"].([]interface{})))
	}
	// Reads must not grow the transcript.
	again := rawSessionGET(t, s, "/api/sessions/"+id+"?limit=50")
	if len(again) != len(page) {
		t.Fatalf("repeated paged GET changed the payload %d -> %d", len(page), len(again))
	}
	var b2 map[string]interface{}
	if err := json.Unmarshal(again, &b2); err != nil {
		t.Fatal(err)
	}
	if int(b2["total"].(float64)) != 1200 {
		t.Fatalf("total grew to %v; a GET mutated the transcript", b2["total"])
	}
}

func rawSessionGET(t *testing.T, s *Server, url string) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	s.handleSessionSub(w, httptest.NewRequest(http.MethodGet, url, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%s status %d", url, w.Code)
	}
	return w.Body.Bytes()
}
