package session

import (
	"strings"

	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/token"
)

// normalizeOutboundChatMessages fixes message order for strict OpenAI-compatible
// backends (vLLM etc.): "System message must be at the beginning."
// - Merges all leading consecutive system messages into one
// - Demotes any system that appears after user/assistant/tool to a user note
// - Sanitizes tool-call / tool-result pairs (orphan tools, missing names)
func normalizeOutboundChatMessages(msgs []model.Message) []model.Message {
	if len(msgs) == 0 {
		return msgs
	}
	var sysParts []string
	i := 0
	for i < len(msgs) && msgs[i].Role == "system" {
		t := strings.TrimSpace(msgs[i].Content.PlainText())
		if t != "" {
			sysParts = append(sysParts, t)
		}
		i++
	}
	rest := make([]model.Message, 0, len(msgs)-i)
	for ; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == "system" {
			// Orphan system mid-conversation — demote (never valid for strict APIs)
			t := strings.TrimSpace(m.Content.PlainText())
			if t == "" {
				continue
			}
			m.Role = "user"
			m.Content = model.ContentFromText("[system note]\n" + t)
			m.ToolCalls = nil
			m.ToolCallID = ""
			m.Name = ""
		}
		rest = append(rest, m)
	}
	rest = sanitizeToolCallHistory(rest)
	out := make([]model.Message, 0, 1+len(rest))
	if len(sysParts) > 0 {
		out = append(out, model.Message{
			Role:    "system",
			Content: model.ContentFromText(strings.Join(sysParts, "\n\n")),
		})
	}
	out = append(out, rest...)
	return out
}

// sanitizeToolCallHistory repairs tool rounds for strict providers (Gemini OpenAI-compat):
//   - Fills missing tool message name from the matching assistant tool_call
//   - Demotes orphan tool results (no prior tool_call_id in history) to user notes
//   - Collapses incomplete tool rounds (assistant tool_calls without results, or
//     tool_calls that lost provider extra_content after reload) into plain text so
//     Gemini does not 400 on empty function_response.name / missing thought_signature
//   - On a partial parallel round, keeps answered tool_calls and drops only the
//     unanswered ones so already-emitted tool rows stay paired (session 0wjk29hb6x)
func sanitizeToolCallHistory(msgs []model.Message) []model.Message {
	if len(msgs) == 0 {
		return msgs
	}
	type pendingCall struct {
		name     string
		hasExtra bool
	}
	out := make([]model.Message, 0, len(msgs))
	// ids opened by the most recent assistant tool_calls block that is still open
	open := map[string]pendingCall{}
	var openOrder []string

	flushIncomplete := func() {
		if len(open) == 0 {
			return
		}
		// Rewrite the last assistant message in out if it carried these tool_calls.
		for i := len(out) - 1; i >= 0; i-- {
			if out[i].Role != "assistant" || len(out[i].ToolCalls) == 0 {
				continue
			}
			var names []string
			for _, id := range openOrder {
				if p, ok := open[id]; ok {
					label := p.name
					if label == "" {
						label = id
					} else {
						label = label + " (" + id + ")"
					}
					names = append(names, label)
				}
			}
			var kept []model.ToolCall
			for _, tc := range out[i].ToolCalls {
				id := strings.TrimSpace(tc.ID)
				if id == "" {
					name := strings.TrimSpace(tc.Function.Name)
					if name == "" {
						name = "tool"
					}
					names = append(names, name)
					continue
				}
				if _, unanswered := open[id]; unanswered {
					continue
				}
				kept = append(kept, tc)
			}
			note := "[prior tool calls not fully restored in history: " + strings.Join(names, ", ") + "]"
			txt := strings.TrimSpace(out[i].Content.PlainText())
			if txt != "" {
				txt = txt + "\n" + note
			} else {
				txt = note
			}
			out[i].Content = model.ContentFromText(txt)
			if len(kept) == 0 {
				out[i].ToolCalls = nil
			} else {
				out[i].ToolCalls = kept
			}
			break
		}
		open = map[string]pendingCall{}
		openOrder = nil
	}

	for _, m := range msgs {
		switch m.Role {
		case "assistant":
			if len(m.ToolCalls) > 0 {
				// New tool round supersedes any incomplete previous one
				flushIncomplete()
				open = map[string]pendingCall{}
				openOrder = nil
				for _, tc := range m.ToolCalls {
					id := strings.TrimSpace(tc.ID)
					if id == "" {
						continue
					}
					open[id] = pendingCall{
						name:     strings.TrimSpace(tc.Function.Name),
						hasExtra: len(tc.ExtraContent) > 0,
					}
					openOrder = append(openOrder, id)
				}
				out = append(out, m)
				continue
			}
			flushIncomplete()
			out = append(out, m)
		case "tool":
			id := strings.TrimSpace(m.ToolCallID)
			p, ok := open[id]
			if !ok || id == "" {
				// Orphan tool result (typical after MD reload: tool rows without assistant tool_calls)
				name := strings.TrimSpace(m.Name)
				if name == "" {
					name = "tool"
				}
				txt := strings.TrimSpace(m.Content.PlainText())
				out = append(out, model.Message{
					Role:    "user",
					Content: model.ContentFromText("[prior " + name + " result]\n" + txt),
				})
				continue
			}
			if strings.TrimSpace(m.Name) == "" {
				m.Name = p.name
			}
			if strings.TrimSpace(m.Name) == "" {
				// Still empty — demote rather than send invalid function_response
				txt := strings.TrimSpace(m.Content.PlainText())
				out = append(out, model.Message{
					Role:    "user",
					Content: model.ContentFromText("[prior tool result]\n" + txt),
				})
				delete(open, id)
				continue
			}
			out = append(out, m)
			delete(open, id)
			// If all open calls resolved, clear order
			if len(open) == 0 {
				openOrder = nil
			}
		case "user":
			flushIncomplete()
			out = append(out, m)
		default:
			flushIncomplete()
			out = append(out, m)
		}
	}
	flushIncomplete()
	return enforceToolCallPairs(out)
}

// enforceToolCallPairs is the last sweep after sanitizeToolCallHistory.
// Invariant: every role=tool row is immediately preceded by an assistant
// whose ToolCalls include that ToolCallID (or by another tool row of the
// same round), and every remaining ToolCalls entry has a matching tool row
// after it. A surviving orphan tool is demoted to a user note so a later
// send cannot 400 the session (session 0wjk29hb6x).
func enforceToolCallPairs(msgs []model.Message) []model.Message {
	if len(msgs) == 0 {
		return msgs
	}
	out := make([]model.Message, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		m := msgs[i]
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			j := i + 1
			var tools []model.Message
			for j < len(msgs) && msgs[j].Role == "tool" {
				tools = append(tools, msgs[j])
				j++
			}
			used := make([]bool, len(tools))
			var kept []model.ToolCall
			var dropped []string
			for _, tc := range m.ToolCalls {
				id := strings.TrimSpace(tc.ID)
				matched := -1
				if id != "" {
					for k, t := range tools {
						if used[k] {
							continue
						}
						if strings.TrimSpace(t.ToolCallID) == id {
							matched = k
							break
						}
					}
				}
				if matched >= 0 {
					used[matched] = true
					kept = append(kept, tc)
					continue
				}
				name := strings.TrimSpace(tc.Function.Name)
				if name == "" {
					name = "tool"
				}
				if id != "" {
					name = name + " (" + id + ")"
				}
				dropped = append(dropped, name)
			}
			if len(dropped) > 0 {
				note := "[prior tool calls not fully restored in history: " + strings.Join(dropped, ", ") + "]"
				txt := strings.TrimSpace(m.Content.PlainText())
				if !strings.Contains(txt, "[prior tool calls not fully restored in history:") {
					if txt != "" {
						txt = txt + "\n" + note
					} else {
						txt = note
					}
					m.Content = model.ContentFromText(txt)
				}
			}
			if len(kept) == 0 {
				m.ToolCalls = nil
			} else {
				m.ToolCalls = kept
			}
			out = append(out, m)
			for k, t := range tools {
				if used[k] && len(kept) > 0 {
					out = append(out, t)
					continue
				}
				out = append(out, demoteOrphanTool(t))
			}
			i = j
			continue
		}
		if m.Role == "tool" {
			out = append(out, demoteOrphanTool(m))
			i++
			continue
		}
		out = append(out, m)
		i++
	}
	return out
}

func demoteOrphanTool(m model.Message) model.Message {
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = "tool"
	}
	txt := strings.TrimSpace(m.Content.PlainText())
	return model.Message{
		Role:    "user",
		Content: model.ContentFromText("[prior " + name + " result]\n" + txt),
	}
}

// trimHistory returns a deep-enough copy of messages that fits within budget tokens.
// Always keeps leading system message(s) and prefers the newest messages.
// Works on sentinel form (marble-att://), never base64 (ADR-0019).
func trimHistory(messages []model.Message, budget int, toolSchemaEstimate int) []model.Message {
	if budget < 512 {
		budget = 512
	}
	available := budget - toolSchemaEstimate
	if available < 256 {
		available = 256
	}

	msgs := cloneMessages(messages)

	if estimateAll(msgs) <= available {
		return msgs
	}

	// Keep all leading consecutive system messages (soul + compact + base).
	var system []model.Message
	rest := msgs
	i := 0
	for i < len(msgs) && msgs[i].Role == "system" {
		system = append(system, msgs[i])
		i++
	}
	rest = msgs[i:]

	sysCost := estimateAll(system)
	for len(rest) > 1 && sysCost+estimateAll(rest) > available {
		rest = rest[1:]
	}

	for sysCost+estimateAll(rest) > available && len(rest) > 0 {
		i := 0
		pt := rest[i].Content.PlainText()
		if len(pt) > 200 {
			rest[i].Content = model.ContentFromText(pt[:200] + "\n…[trimmed for context budget]")
			// drop image parts when trimming text of a multimodal message under pressure
			if rest[i].Content.HasImages() || len(rest[i].Content.Parts) > 0 {
				// keep text only after trim
			}
		} else if len(rest) > 1 {
			rest = rest[1:]
		} else {
			maxChars := available * 3
			if maxChars < 100 {
				maxChars = 100
			}
			pt = rest[0].Content.PlainText()
			if len(pt) > maxChars {
				rest[0].Content = model.ContentFromText("…[trimmed]\n" + pt[len(pt)-maxChars:])
			}
			break
		}
	}

	out := make([]model.Message, 0, len(system)+len(rest))
	out = append(out, system...)
	out = append(out, rest...)
	return out
}

func cloneMessages(in []model.Message) []model.Message {
	out := make([]model.Message, len(in))
	for i, m := range in {
		out[i] = m
		out[i].Content = model.CloneContent(m.Content)
		if len(m.ToolCalls) > 0 {
			tc := make([]model.ToolCall, len(m.ToolCalls))
			copy(tc, m.ToolCalls)
			out[i].ToolCalls = tc
		}
	}
	return out
}

func estimateAll(msgs []model.Message) int {
	total := 0
	for _, m := range msgs {
		total += token.Estimate(m.Role) + token.Estimate(m.Name) + token.Estimate(m.ToolCallID) + 8
		total += estimateContent(m.Content)
		for _, tc := range m.ToolCalls {
			total += token.Estimate(tc.ID) + token.Estimate(tc.Function.Name) + token.Estimate(tc.Function.Arguments) + 8
		}
	}
	return total
}

func estimateContent(c model.Content) int {
	if len(c.Parts) == 0 {
		return token.Estimate(c.Text)
	}
	n := 0
	for _, p := range c.Parts {
		switch p.Type {
		case "text":
			n += token.Estimate(p.Text)
		case "image_url":
			// sentinel marble-att:// — no base64 length; use default image tokens
			n += token.DefaultImageTokens
		default:
			n += 8
		}
	}
	return n
}

func estimateTools(tools []model.ToolSpec) int {
	n := 200
	for _, t := range tools {
		n += token.Estimate(t.Function.Name) + token.Estimate(t.Function.Description) + 80
	}
	return n
}

// truncateContentText shortens plain text content.
func truncateContentText(c model.Content, max int) model.Content {
	pt := c.PlainText()
	if len(pt) <= max {
		return c
	}
	return model.ContentFromText(pt[:max] + "…")
}

// dropImageParts removes image_url parts; returns whether any were dropped.
func dropImageParts(c model.Content) (model.Content, bool) {
	if len(c.Parts) == 0 {
		return c, false
	}
	var kept []model.ContentPart
	dropped := false
	for _, p := range c.Parts {
		if p.Type == "image_url" {
			dropped = true
			continue
		}
		kept = append(kept, p)
	}
	if !dropped {
		return c, false
	}
	if len(kept) == 0 {
		return model.ContentFromText("[image attachment omitted: model has no image support]"), true
	}
	// if only text parts, may collapse to text
	allText := true
	var b strings.Builder
	for _, p := range kept {
		if p.Type != "text" {
			allText = false
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(p.Text)
	}
	if allText {
		return model.ContentFromText(b.String()), true
	}
	return model.ContentFromParts(kept), true
}
