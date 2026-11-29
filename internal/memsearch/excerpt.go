package memsearch

import "strings"

// ExcerptMaxChars caps a heading-scoped excerpt. The window is the heading
// breadcrumb plus the paragraph that holds the match, collapsed to one line.
const ExcerptMaxChars = 400

// headingExcerpt returns the ATX heading breadcrumb and the paragraph that
// contains the first case-folded term match. ok is false when no term occurs
// in the body, and the caller keeps the FTS snippet.
func headingExcerpt(body string, terms []string) (string, bool) {
	folded := make([]string, 0, len(terms))
	for _, t := range terms {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" {
			folded = append(folded, t)
		}
	}
	if body == "" || len(folded) == 0 {
		return "", false
	}
	lines := strings.Split(body, "\n")
	type head struct {
		line, level int
		text        string
	}
	var heads []head
	inFence := false
	matchLine := -1
	for i, ln := range lines {
		trim := strings.TrimSpace(ln)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			inFence = !inFence
		} else if !inFence {
			if m := atxHeading.FindStringSubmatch(strings.TrimRight(ln, "\r")); m != nil {
				text := strings.TrimSpace(m[1])
				if text != "" {
					heads = append(heads, head{i, headingLevel(ln), text})
				}
			}
		}
		if matchLine < 0 && lineHasTerm(ln, folded) {
			matchLine = i
		}
	}
	if matchLine < 0 {
		return "", false
	}

	var stack []head
	headingLine := -1
	for _, h := range heads {
		if h.line > matchLine {
			break
		}
		for len(stack) > 0 && stack[len(stack)-1].level >= h.level {
			stack = stack[:len(stack)-1]
		}
		stack = append(stack, h)
		headingLine = h.line
	}
	crumb := make([]string, len(stack))
	for i, h := range stack {
		crumb[i] = h.text
	}
	breadcrumb := strings.Join(crumb, " > ")

	start := 0
	end := len(lines)
	if headingLine >= 0 {
		start = headingLine
		level := stack[len(stack)-1].level
		for _, h := range heads {
			if h.line > headingLine && h.level <= level {
				end = h.line
				break
			}
		}
	}
	var paras []string
	var cur []string
	flush := func() {
		if len(cur) == 0 {
			return
		}
		paras = append(paras, strings.Join(cur, " "))
		cur = cur[:0]
	}
	for _, ln := range lines[start:end] {
		if strings.TrimSpace(ln) == "" {
			flush()
			continue
		}
		cur = append(cur, strings.TrimSpace(ln))
	}
	flush()

	var picked []string
	for _, p := range paras {
		if !lineHasTerm(p, folded) {
			continue
		}
		// The heading line is already the breadcrumb. Keep it only when the
		// match itself is in the heading and there is no later paragraph.
		if breadcrumb != "" && headingText(p) == crumb[len(crumb)-1] && len(paras) > 1 {
			continue
		}
		picked = append(picked, p)
	}
	if len(picked) == 0 {
		for _, p := range paras {
			if headingText(p) == "" || (len(crumb) > 0 && headingText(p) != crumb[len(crumb)-1]) {
				picked = append(picked, p)
				break
			}
		}
	}
	text := breadcrumb
	if len(picked) > 0 {
		bodyText := strings.Join(picked, " ")
		if text != "" {
			text += " " + bodyText
		} else {
			text = bodyText
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return "", false
	}
	return clipExcerpt(text, folded, ExcerptMaxChars), true
}

func headingText(line string) string {
	m := atxHeading.FindStringSubmatch(strings.TrimRight(line, "\r"))
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func lineHasTerm(line string, terms []string) bool {
	low := strings.ToLower(line)
	for _, t := range terms {
		if strings.Contains(low, t) {
			return true
		}
	}
	return false
}

func headingLevel(line string) int {
	n := 0
	for _, r := range line {
		if r != '#' {
			break
		}
		n++
	}
	return n
}

// clipExcerpt collapses nothing further. When s is longer than max it keeps
// the start and the match, with an ellipsis on each side that was cut.
func clipExcerpt(s string, terms []string, max int) string {
	if len(s) <= max {
		return s
	}
	const ell = "…"
	low := strings.ToLower(s)
	if len(low) != len(s) {
		if max <= len(ell) {
			return ell
		}
		return s[:max-len(ell)] + ell
	}
	idx, tlen := -1, 0
	for _, t := range terms {
		if i := strings.Index(low, t); i >= 0 && (idx < 0 || i < idx) {
			idx = i
			tlen = len(t)
		}
	}
	if idx < 0 || idx+tlen <= max-len(ell) {
		return s[:max-len(ell)] + ell
	}
	prefix := max / 5
	if prefix > idx {
		prefix = idx
	}
	rest := max - prefix - 2*len(ell)
	if prefix < idx {
		// ellipsis between the heading prefix and the match window
	} else {
		rest = max - prefix - len(ell)
	}
	if rest < tlen {
		rest = tlen
	}
	matchStart := idx - (rest-tlen)/2
	if matchStart < 0 {
		matchStart = 0
	}
	if prefix > 0 && matchStart < prefix {
		matchStart = prefix
	}
	matchEnd := matchStart + rest
	if matchEnd > len(s) {
		matchEnd = len(s)
		matchStart = matchEnd - rest
		if matchStart < 0 {
			matchStart = 0
		}
	}
	var b strings.Builder
	if prefix > 0 && matchStart > 0 {
		b.WriteString(s[:prefix])
		if prefix < matchStart {
			b.WriteString(ell)
		}
	} else if matchStart > 0 {
		b.WriteString(ell)
	}
	b.WriteString(s[matchStart:matchEnd])
	if matchEnd < len(s) {
		b.WriteString(ell)
	}
	out := b.String()
	if len(out) > max {
		return out[:max-len(ell)] + ell
	}
	return out
}

// SectionByHeading returns the ATX section whose heading contains heading,
// case-insensitively, from that heading through the line before the next
// heading of the same or higher level. A heading inside a fence is ignored.
func SectionByHeading(text, heading string) (string, bool) {
	want := strings.ToLower(strings.TrimSpace(heading))
	if want == "" {
		return text, true
	}
	lines := strings.Split(text, "\n")
	inFence := false
	start, level := -1, 0
	for i, ln := range lines {
		trim := strings.TrimSpace(ln)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		m := atxHeading.FindStringSubmatch(strings.TrimRight(ln, "\r"))
		if m == nil {
			continue
		}
		htext := strings.TrimSpace(m[1])
		lv := headingLevel(ln)
		if start >= 0 && lv <= level {
			return strings.TrimRight(strings.Join(lines[start:i], "\n"), "\n"), true
		}
		if start < 0 && strings.Contains(strings.ToLower(htext), want) {
			start = i
			level = lv
		}
	}
	if start >= 0 {
		return strings.TrimRight(strings.Join(lines[start:], "\n"), "\n"), true
	}
	return "", false
}
