package session

import (
	"testing"
	"time"
)

func TestLoadedSkillName(t *testing.T) {
	if got := loadedSkillName("skill_load", `{"name":"grok-usage"}`, "# Grok usage\n"); got != "grok-usage" {
		t.Fatalf("got %q", got)
	}
	if got := loadedSkillName("skill_load", `{"name":"grok-usage"}`, "error: skill \"grok-usage\" not found"); got != "" {
		t.Fatalf("failed load should be empty, got %q", got)
	}
	if got := loadedSkillName("skill_search", `{"query":"grok"}`, "grok-usage"); got != "" {
		t.Fatalf("search should be empty, got %q", got)
	}
	if got := loadedSkillName("skill_load", `{`, "ok"); got != "" {
		t.Fatalf("bad args should be empty, got %q", got)
	}
}

func TestSkillSurvivesMarkdownRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := newSession("skill01abc", "t")
	s.mu.Lock()
	s.appendUI(Message{ID: "m1", Role: "user", Content: "use the skill", CreatedAt: now})
	s.appendUI(Message{
		ID: "t1", Role: "tool", ToolName: "skill_load", ToolCallID: "c1",
		Content: "skill_load → # playbook", CreatedAt: now, Skill: "grok-usage",
	})
	s.appendUI(Message{ID: "m2", Role: "assistant", Content: "done", CreatedAt: now})
	s.mu.Unlock()

	r1, raw := reloadRoundTrip(t, s)
	if len(r1.ui) != 3 {
		t.Fatalf("messages %d\n%s", len(r1.ui), raw)
	}
	if r1.ui[1].Skill != "grok-usage" {
		t.Fatalf("skill lost on reload: %+v\n%s", r1.ui[1], raw)
	}
	if r1.ui[0].Skill != "" || r1.ui[2].Skill != "" {
		t.Fatalf("skill leaked onto non-tool rows: %+v", r1.ui)
	}
}
