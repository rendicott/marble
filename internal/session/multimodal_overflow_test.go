package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/db"
)

func TestBuildUserContentOverflowSpillsInsteadOfError(t *testing.T) {
	mem := t.TempDir()
	ws := t.TempDir()
	sqldb, err := db.Open(mem)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	r := &Runner{Cfg: config.Config{Workspace: ws}}
	r.Reg = NewRegistry(r, nil, sqldb, ws, "m")

	const sess = "sessspill01"
	var ids []string
	for i := 0; i < db.AttMaxPerMessage+1; i++ {
		name := fmt.Sprintf("note-%d.txt", i+1)
		row, err := r.StageAttachment(sess, name, []byte(fmt.Sprintf("body %d\n", i+1)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, row.ID)
	}

	content, uis, err := r.buildUserContent(sess, "please read these", ids)
	if err != nil {
		t.Fatalf("overflow should spill, not error: %v", err)
	}
	if len(uis) != len(ids) {
		t.Fatalf("uis=%d want %d", len(uis), len(ids))
	}
	plain := content.PlainText()
	if !strings.Contains(plain, "please read these") {
		t.Fatalf("typed text missing:\n%s", plain)
	}
	if !strings.Contains(plain, overflowSpillHeader) {
		t.Fatalf("spill note missing:\n%s", plain)
	}
	if !strings.Contains(plain, "[attachment note-1.txt") {
		t.Fatalf("first attachments should still inject:\n%s", plain)
	}
	if strings.Contains(plain, "[attachment note-11.txt") {
		t.Fatalf("overflow attachment should not inject:\n%s", plain)
	}
	spill := filepath.Join(ws, ".attachments", sess, "tmp", ids[len(ids)-1]+".txt")
	got, err := os.ReadFile(spill)
	if err != nil {
		t.Fatalf("spilled file: %v", err)
	}
	if string(got) != "body 11\n" {
		t.Fatalf("spilled bytes %q", got)
	}
	if !strings.Contains(plain, ".attachments/"+sess+"/tmp/"+ids[len(ids)-1]+".txt") {
		t.Fatalf("spill path missing from note:\n%s", plain)
	}
}

func TestBuildUserContentSizeOverflowSpills(t *testing.T) {
	mem := t.TempDir()
	ws := t.TempDir()
	sqldb, err := db.Open(mem)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	r := &Runner{Cfg: config.Config{Workspace: ws}}
	r.Reg = NewRegistry(r, nil, sqldb, ws, "m")

	const sess = "sessspill02"
	chunk := bytesRepeat('a', 7<<20)
	var ids []string
	for i := 0; i < 3; i++ {
		row, err := r.StageAttachment(sess, fmt.Sprintf("big-%d.txt", i+1), chunk)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, row.ID)
	}
	content, _, err := r.buildUserContent(sess, "three big files", ids)
	if err != nil {
		t.Fatalf("size overflow should spill, not error: %v", err)
	}
	plain := content.PlainText()
	if !strings.Contains(plain, overflowSpillHeader) {
		t.Fatalf("spill note missing:\n%s", plain)
	}
	spill := filepath.Join(ws, ".attachments", sess, "tmp", ids[2]+".txt")
	if _, err := os.Stat(spill); err != nil {
		t.Fatalf("third file should spill: %v", err)
	}
}

func TestPostMessageKeepsTextWhenAttachmentBuildFails(t *testing.T) {
	mem := t.TempDir()
	ws := t.TempDir()
	sqldb, err := db.Open(mem)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	r := &Runner{Cfg: config.Config{Workspace: ws, Model: "m", HardWall: 2 * time.Second}}
	reg := NewRegistry(r, nil, sqldb, ws, "m")
	r.Reg = reg
	s := reg.Create("keep-text")

	ok := r.postMessage(s, "do not lose this sentence", false, nil, TurnOpts{}, []string{"deadbeefdeadbeefdeadbeefdeadbeef"})
	if !ok {
		t.Fatal("postMessage should keep the typed text")
	}
	s.RequestStop()
	deadline := time.Now().Add(3 * time.Second)
	for s.IsBusy() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var plain string
	for i := range s.history {
		if s.history[i].Role == "user" {
			plain = s.history[i].Content.PlainText()
			break
		}
	}
	if plain == "" {
		t.Fatal("user message missing from history")
	}
	if !strings.Contains(plain, "do not lose this sentence") {
		t.Fatalf("typed text lost:\n%s", plain)
	}
	if !strings.Contains(plain, "attachment processing failed") {
		t.Fatalf("harness note missing:\n%s", plain)
	}
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
