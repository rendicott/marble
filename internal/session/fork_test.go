package session

import (
	"strings"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/agentproc"
	"github.com/rendicott/marble/internal/memory"
)

func TestForkEmptyTextCopiesContext(t *testing.T) {
	root := t.TempDir()
	store, err := memory.New(root)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(nil, store, nil, root, "m")
	src := reg.Create("Planning the fork")
	src.mu.Lock()
	src.appendUI(Message{ID: "m1", Role: "user", Content: "hello from source", CreatedAt: time.Unix(100, 0).UTC()})
	src.appendUI(Message{ID: "m2", Role: "assistant", Content: "ack", CreatedAt: time.Unix(101, 0).UTC()})
	src.ModelID = "catalog-a"
	src.ProviderModel = "provider-a"
	src.AgentPresetID = "grok"
	src.AgentCWD = "projects/app"
	src.ReasoningEffort = "high"
	src.ImageLimit = 3
	src.ImageLimitBy = "harness"
	src.SinkOverrides = map[string]string{"orb": "off"}
	src.subprocessContext = agentproc.ContextSpec{Set: true, Sources: []string{"full"}, MaxChars: 1000}
	src.mu.Unlock()

	before := src.SnapshotDoc(root, "m")
	sum, err := reg.Fork(src.ID, "  ", nil, nil, TurnOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ID == "" || sum.ID == src.ID {
		t.Fatalf("new id %q", sum.ID)
	}
	if sum.ParentID != src.ID {
		t.Fatalf("parent %q want %q", sum.ParentID, src.ID)
	}
	if !strings.HasPrefix(sum.Title, "Fork · ") {
		t.Fatalf("title %q", sum.Title)
	}
	if !sum.TitleCustom {
		t.Fatal("fork title should be custom")
	}
	if sum.Status != "active" || sum.ClosedAt != nil {
		t.Fatalf("status %q closed %v", sum.Status, sum.ClosedAt)
	}
	if sum.ModelID != "catalog-a" || sum.Model != "provider-a" {
		t.Fatalf("model id %q model %q", sum.ModelID, sum.Model)
	}
	if sum.AgentPresetID != "grok" || sum.AgentCWD != "projects/app" {
		t.Fatalf("preset %q cwd %q", sum.AgentPresetID, sum.AgentCWD)
	}
	if sum.ReasoningEffort != "high" || sum.ImageLimit.Mode != "number" || sum.ImageLimit.Value != 3 || sum.ImageLimit.By != "harness" {
		t.Fatalf("effort %q image %+v", sum.ReasoningEffort, sum.ImageLimit)
	}
	if sum.SubprocessContext == nil || !sum.SubprocessContext.Set || sum.SubprocessContext.MaxChars != 1000 {
		t.Fatalf("subprocess context %+v", sum.SubprocessContext)
	}
	if sum.SinkOverrides["orb"] != "off" {
		t.Fatalf("sinks %+v", sum.SinkOverrides)
	}

	forked, ok := reg.Get(sum.ID)
	if !ok {
		t.Fatal("fork not live")
	}
	after := forked.SnapshotDoc(root, "m")
	if len(after.Messages) != len(before.Messages) || sum.MessageCount != len(before.Messages) {
		t.Fatalf("messages fork %d summary %d source %d", len(after.Messages), sum.MessageCount, len(before.Messages))
	}
	for i := range before.Messages {
		if after.Messages[i].ID != before.Messages[i].ID ||
			after.Messages[i].Role != before.Messages[i].Role ||
			after.Messages[i].Content != before.Messages[i].Content {
			t.Fatalf("message %d\n got %#v\nwant %#v", i, after.Messages[i], before.Messages[i])
		}
	}
	srcAfter := src.SnapshotDoc(root, "m")
	if len(srcAfter.Messages) != len(before.Messages) || srcAfter.Messages[0].Content != before.Messages[0].Content {
		t.Fatal("source transcript changed")
	}

	disk, err := store.ReadSession(sum.ID)
	if err != nil {
		t.Fatal(err)
	}
	if disk.ParentID != src.ID || len(disk.Messages) != len(before.Messages) || disk.Messages[1].Content != "ack" {
		t.Fatalf("disk parent %q messages %#v", disk.ParentID, disk.Messages)
	}
	if disk.ModelID != "catalog-a" || disk.AgentCWD != "projects/app" {
		t.Fatalf("disk model %q cwd %q", disk.ModelID, disk.AgentCWD)
	}
}

func TestForkClosedAndUnknown(t *testing.T) {
	root := t.TempDir()
	store, err := memory.New(root)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(nil, store, nil, root, "m")

	if _, err := reg.Fork("missing-session", "", nil, nil, TurnOpts{}); err == nil || err.Error() != "session not found" {
		t.Fatalf("unknown: %v", err)
	}

	src := reg.Create("done")
	if err := reg.Close(src.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Fork(src.ID, "", nil, nil, TurnOpts{}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("closed: %v", err)
	}

	live := reg.Create("busy one")
	if !live.BeginExclusive() {
		t.Fatal("expected lock")
	}
	if _, err := reg.Fork(live.ID, "", nil, nil, TurnOpts{}); !IsBusy(err) {
		t.Fatalf("busy: %v", err)
	}
	live.EndExclusive()
}

func TestForkTitleTrimsLongSource(t *testing.T) {
	title := forkTitle(strings.Repeat("a", 200))
	if !strings.HasPrefix(title, "Fork · ") {
		t.Fatalf("prefix %q", title)
	}
	if len([]rune(title)) != 120 {
		t.Fatalf("runes %d", len([]rune(title)))
	}
}
