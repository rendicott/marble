package session

import (
	"strings"
	"testing"

	"github.com/rendicott/marble/internal/model"
)

func TestNormalizeOutboundMergesLeadingSystems(t *testing.T) {
	in := []model.Message{
		{Role: "system", Content: model.ContentFromText("base prompt")},
		{Role: "system", Content: model.ContentFromText("soul rules")},
		{Role: "system", Content: model.ContentFromText("[compacted history]\nsummary")},
		{Role: "user", Content: model.ContentFromText("hi")},
		{Role: "assistant", Content: model.ContentFromText("hello")},
	}
	out := normalizeOutboundChatMessages(in)
	if len(out) != 3 {
		t.Fatalf("len=%d want 3: %+v", len(out), roles(out))
	}
	if out[0].Role != "system" {
		t.Fatalf("first role %s", out[0].Role)
	}
	txt := out[0].Content.PlainText()
	for _, want := range []string{"base prompt", "soul rules", "compacted history"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("merged system missing %q:\n%s", want, txt)
		}
	}
	if out[1].Role != "user" || out[2].Role != "assistant" {
		t.Fatalf("rest roles %v", roles(out))
	}
}

func TestNormalizeOutboundDemotesMidSystem(t *testing.T) {
	in := []model.Message{
		{Role: "system", Content: model.ContentFromText("base")},
		{Role: "user", Content: model.ContentFromText("u1")},
		{Role: "system", Content: model.ContentFromText("orphan system")},
		{Role: "assistant", Content: model.ContentFromText("a1")},
	}
	out := normalizeOutboundChatMessages(in)
	if out[0].Role != "system" {
		t.Fatal("want leading system")
	}
	for i := 1; i < len(out); i++ {
		if out[i].Role == "system" {
			t.Fatalf("system at index %d after non-system", i)
		}
	}
	if out[2].Role != "user" || !strings.Contains(out[2].Content.PlainText(), "orphan system") {
		t.Fatalf("orphan not demoted: %+v", out[2])
	}
}

func TestSanitizeOrphanToolResults(t *testing.T) {
	// MD reload shape: tool row without a preceding assistant tool_calls block
	in := []model.Message{
		{Role: "user", Content: model.ContentFromText("ssh please")},
		{Role: "tool", Content: model.ContentFromText("found host"), Name: "memory_search", ToolCallID: "c1"},
		{Role: "user", Content: model.ContentFromText("try again")},
	}
	out := sanitizeToolCallHistory(in)
	if len(out) != 3 {
		t.Fatalf("len=%d roles=%v", len(out), roles(out))
	}
	if out[1].Role != "user" || !strings.Contains(out[1].Content.PlainText(), "memory_search") {
		t.Fatalf("orphan tool not demoted: %+v", out[1])
	}
	if out[2].Role != "user" {
		t.Fatalf("last user lost: %v", roles(out))
	}
}

func TestSanitizeFillsToolName(t *testing.T) {
	in := []model.Message{
		{Role: "user", Content: model.ContentFromText("go")},
		{Role: "assistant", ToolCalls: []model.ToolCall{
			{ID: "c1", Type: "function", Function: model.FunctionCall{Name: "memory_search", Arguments: `{"q":"x"}`},
				ExtraContent: []byte(`{"google":{"thought_signature":"SIG"}}`)},
		}},
		{Role: "tool", Content: model.ContentFromText("ok"), ToolCallID: "c1"}, // name missing
	}
	out := sanitizeToolCallHistory(in)
	if len(out) != 3 || out[2].Role != "tool" {
		t.Fatalf("roles=%v", roles(out))
	}
	if out[2].Name != "memory_search" {
		t.Fatalf("name not filled: %q", out[2].Name)
	}
}

func TestSanitizeIncompleteToolRound(t *testing.T) {
	in := []model.Message{
		{Role: "user", Content: model.ContentFromText("go")},
		{Role: "assistant", ToolCalls: []model.ToolCall{
			{ID: "c1", Type: "function", Function: model.FunctionCall{Name: "memory_search", Arguments: `{}`}},
		}},
		// no tool result — user continues
		{Role: "user", Content: model.ContentFromText("try again")},
	}
	out := sanitizeToolCallHistory(in)
	// assistant tool_calls should be collapsed so Gemini does not see dangling calls
	if len(out) != 3 {
		t.Fatalf("len=%d roles=%v", len(out), roles(out))
	}
	if len(out[1].ToolCalls) != 0 {
		t.Fatalf("expected tool_calls cleared, got %d", len(out[1].ToolCalls))
	}
	if !strings.Contains(out[1].Content.PlainText(), "memory_search") {
		t.Fatalf("want note about tools: %q", out[1].Content.PlainText())
	}
}

func TestSanitizePartialParallelRound(t *testing.T) {
	// Session 0wjk29hb6x: parallel round, only c0 answered, then user "continue".
	// Clearing every ToolCalls left the c0 tool row orphaned and DeepSeek 400'd.
	in := []model.Message{
		{Role: "user", Content: model.ContentFromText("go")},
		{Role: "assistant", ToolCalls: []model.ToolCall{
			{ID: "c0", Type: "function", Function: model.FunctionCall{Name: "shell_execute", Arguments: `{}`}},
			{ID: "c1", Type: "function", Function: model.FunctionCall{Name: "shell_execute", Arguments: `{}`}},
		}},
		{Role: "tool", Content: model.ContentFromText("ok"), Name: "shell_execute", ToolCallID: "c0"},
		{Role: "user", Content: model.ContentFromText("continue")},
	}
	out := sanitizeToolCallHistory(in)
	if len(out) != 4 {
		t.Fatalf("len=%d roles=%v", len(out), roles(out))
	}
	if out[1].Role != "assistant" {
		t.Fatalf("assistant lost: %v", roles(out))
	}
	if len(out[1].ToolCalls) != 1 || out[1].ToolCalls[0].ID != "c0" {
		t.Fatalf("want only c0 kept, got %+v", out[1].ToolCalls)
	}
	if out[2].Role != "tool" || out[2].ToolCallID != "c0" {
		t.Fatalf("c0 tool row not kept: %+v", out[2])
	}
	note := out[1].Content.PlainText()
	if !strings.Contains(note, "c1") {
		t.Fatalf("note should mention dropped c1: %q", note)
	}
	assertToolCallInvariant(t, out)
}

func TestSanitizeToolCallInvariant(t *testing.T) {
	call := func(id, name string) model.ToolCall {
		return model.ToolCall{ID: id, Type: "function", Function: model.FunctionCall{Name: name, Arguments: `{}`}}
	}
	tool := func(id, name, body string) model.Message {
		return model.Message{Role: "tool", Content: model.ContentFromText(body), Name: name, ToolCallID: id}
	}
	asst := func(calls ...model.ToolCall) model.Message {
		return model.Message{Role: "assistant", ToolCalls: calls}
	}
	user := func(s string) model.Message {
		return model.Message{Role: "user", Content: model.ContentFromText(s)}
	}

	cases := []struct {
		name string
		in   []model.Message
	}{
		{
			name: "all answered",
			in: []model.Message{
				user("go"),
				asst(call("c0", "shell_execute"), call("c1", "shell_execute")),
				tool("c0", "shell_execute", "a"),
				tool("c1", "shell_execute", "b"),
				user("next"),
			},
		},
		{
			name: "none answered",
			in: []model.Message{
				user("go"),
				asst(call("c0", "shell_execute"), call("c1", "shell_execute")),
				user("continue"),
			},
		},
		{
			name: "partial",
			in: []model.Message{
				user("go"),
				asst(call("c0", "shell_execute"), call("c1", "shell_execute")),
				tool("c0", "shell_execute", "ok"),
				user("continue"),
			},
		},
		{
			name: "duplicate ids",
			in: []model.Message{
				user("go"),
				asst(call("c0", "shell_execute"), call("c0", "shell_execute")),
				tool("c0", "shell_execute", "ok"),
				user("continue"),
			},
		},
		{
			name: "empty ids",
			in: []model.Message{
				user("go"),
				asst(call("", "shell_execute"), call("c1", "file_read")),
				tool("c1", "file_read", "ok"),
				user("continue"),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := sanitizeToolCallHistory(tc.in)
			assertToolCallInvariant(t, out)
		})
	}
}

func assertToolCallInvariant(t *testing.T, msgs []model.Message) {
	t.Helper()
	for i, m := range msgs {
		if m.Role == "tool" {
			id := strings.TrimSpace(m.ToolCallID)
			if id == "" {
				t.Fatalf("tool at %d has empty id", i)
			}
			ok := false
			for j := i - 1; j >= 0; j-- {
				if msgs[j].Role == "assistant" {
					for _, tc := range msgs[j].ToolCalls {
						if tc.ID == id {
							ok = true
						}
					}
					break
				}
				if msgs[j].Role != "tool" {
					break
				}
			}
			if !ok {
				t.Fatalf("orphan tool %s at %d roles=%v", id, i, roles(msgs))
			}
		}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			need := map[string]int{}
			for _, tc := range m.ToolCalls {
				id := strings.TrimSpace(tc.ID)
				if id == "" {
					t.Fatalf("assistant at %d kept empty tool_call id", i)
				}
				need[id]++
			}
			for j := i + 1; j < len(msgs) && msgs[j].Role == "tool"; j++ {
				need[msgs[j].ToolCallID]--
			}
			for id, n := range need {
				if n != 0 {
					t.Fatalf("assistant at %d tool_call %s unmatched (delta %d)", i, id, n)
				}
			}
		}
	}
}

func roles(msgs []model.Message) []string {
	var r []string
	for _, m := range msgs {
		r = append(r, m.Role)
	}
	return r
}
