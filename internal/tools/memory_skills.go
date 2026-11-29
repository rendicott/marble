package tools

import (
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/rendicott/marble/internal/memsearch"
)

// junkFactor is the relative junk-tail floor. bm25 is negative and more
// negative is better, so a hit is kept when score <= leader * junkFactor.
// Absolute cutoffs are not comparable across queries; this one is a fraction
// of the best hit. The leader is always kept, and so is every title hit.
const junkFactor = 0.35

const (
	scoreBandStrong  = 0.60
	scoreBandPartial = 0.30
	// gateCapBase is the cap mode page. gateCapMax is the ceiling once every
	// title hit has been unioned back in — a plain top-3 hid title hits that
	// ranked 4th and 11th in incident B.
	gateCapBase = 3
	gateCapMax  = 5
)

// sinceUntilRejected is the error for the arguments memory_search used to
// accept and ignore. An error, not a note: a note above an unchanged page is
// what the time-bisection loop treated as "narrow further".
const sinceUntilRejected = "since/until are not supported: the memory index carries no time filter, and these arguments were previously accepted and silently ignored. Remove them. To narrow by date, rely on daily/YYYY-MM-DD.md paths or fetch the file and check its date front matter."

type memSearchArgs struct {
	Query      string   `json:"query"`
	Since      string   `json:"since"`
	Until      string   `json:"until"`
	Tags       []string `json:"tags"`
	Scope      string   `json:"scope"` // all|session|daily|knowledge
	MaxResults int      `json:"max_results"`
}

// MemoryHits is a ranked excerpt list for subprocess context (ADR-0031).
func (r *Registry) MemoryHits(query string, max int) []string {
	if r == nil || strings.TrimSpace(r.Memory) == "" || strings.TrimSpace(query) == "" {
		return nil
	}
	if max <= 0 {
		max = agentprocMemoryTopK()
	}
	out, err := r.memorySearchHits(query, "all", max)
	if err != nil || len(out) == 0 {
		return nil
	}
	return out
}

func agentprocMemoryTopK() int { return 5 }

func (r *Registry) memorySearchHits(query, scope string, max int) ([]string, error) {
	a := memSearchArgs{Query: query, Scope: scope, MaxResults: max}
	s, _, err := r.runMemorySearch(a)
	if err != nil {
		return nil, err
	}
	if s == "no matches" || s == "" {
		return nil, nil
	}
	return strings.Split(s, "\n"), nil
}

func (r *Registry) memorySearch(argsJSON string) (string, *ResultSummary, error) {
	var a memSearchArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(a.Query) == "" {
		return "", nil, fmt.Errorf("query is required")
	}
	if strings.TrimSpace(a.Since) != "" || strings.TrimSpace(a.Until) != "" {
		// Record the rejected values and return no hits. ok=0 in the tool log.
		return "", timeRejectedSummary(a), fmt.Errorf("%s", sinceUntilRejected)
	}
	out, sum, err := r.runMemorySearch(a)
	if err != nil {
		return out, sum, err
	}
	if sum != nil && sum.Data["degraded"] == true {
		// Say so in the text as well as the log row: an unranked answer, or
		// "no matches" from a walk that may have stopped early, must not
		// read like a ranked one.
		out = memSearchDegradedNote + "\n" + out
	}
	out = prependSearchNotes(out, a, sum)
	return out, sum, nil
}

// memSearchGateMode reads MARBLE_MEMSEARCH_GATE. The default is advisory:
// a low-discrimination query is labelled and still returned in full.
func memSearchGateMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MARBLE_MEMSEARCH_GATE"))) {
	case "off":
		return "off"
	case "cap":
		return "cap"
	default:
		return "advisory"
	}
}

func timeRejectedSummary(a memSearchArgs) *ResultSummary {
	scope := strings.ToLower(strings.TrimSpace(a.Scope))
	if scope == "" {
		scope = "all"
	}
	tags := append([]string{}, a.Tags...)
	if tags == nil {
		tags = []string{}
	}
	q := memsearch.BuildQuery(a.Query)
	return &ResultSummary{
		Hits:  0,
		Empty: true,
		Data: map[string]interface{}{
			"query":             a.Query,
			"scope":             scope,
			"max_results":       memsearch.ClampMaxResults(a.MaxResults),
			"tags":              tags,
			"since":             a.Since,
			"until":             a.Until,
			"engine":            "fts5",
			"degraded":          false,
			"empty":             true,
			"hit_count":         0,
			"hits":              0,
			"docs":              []map[string]interface{}{},
			"query_fingerprint": queryFingerprint(q.Terms, scope, tags),
		},
	}
}

const memSearchDegradedNote = "[degraded: memory index unavailable; unranked linear scan, may miss documents late in the tree]"

func (r *Registry) runMemorySearch(a memSearchArgs) (string, *ResultSummary, error) {
	started := time.Now()
	scope := strings.ToLower(strings.TrimSpace(a.Scope))
	if scope == "" {
		scope = "all"
	}
	a.MaxResults = memsearch.ClampMaxResults(a.MaxResults)
	tags := make([]string, len(a.Tags))
	copy(tags, a.Tags)
	q := memsearch.BuildQuery(a.Query)
	dropped := q.Dropped
	if dropped == nil {
		dropped = []string{}
	}
	terms := q.Terms
	if terms == nil {
		terms = []string{}
	}
	var (
		hits     []string
		docs     = []map[string]interface{}{}
		scanned  int
		indexed  int
		rejected int
	)
	mode := memSearchGateMode()
	data := map[string]interface{}{
		"query":             a.Query,
		"scope":             scope,
		"max_results":       a.MaxResults,
		"tags":              tags,
		"since":             a.Since,
		"until":             a.Until,
		"engine":            "fts5",
		"match_expr":        q.Expr,
		"phrase_expr":       q.Phrase,
		"terms":             terms,
		"stopwords_dropped": dropped,
		"reindexed":         false,
		"index_age_sec":     int64(-1),
		"degraded":          false,
		"rung":              "",
		"relaxed":           false,
		"ladder_queries":    0,
		"dropped_weak":      0,
		"leader_score":      0.0,
		"term_df":           map[string]any{},
		"max_idf":           0.0,
		"mean_idf":          0.0,
		"would_gate":        false,
		"gate_reason":       "",
		"gate_mode":         mode,
		"score_spread":      0.0,
		"plateau":           false,
		"negations_present": len(q.Negations) > 0,
		"query_fingerprint": queryFingerprint(terms, scope, tags),
	}
	finish := func() (string, *ResultSummary, error) {
		ms := time.Since(started).Milliseconds()
		if ms < 0 {
			ms = 0
		}
		empty := len(hits) == 0
		data["docs"] = docs
		data["hits"] = len(hits)
		data["hit_count"] = len(hits)
		data["empty"] = empty
		data["search_ms"] = ms
		data["docs_scanned"] = scanned
		data["docs_indexed"] = indexed
		data["docs_rejected_tags"] = rejected
		sum := &ResultSummary{Hits: len(hits), Empty: empty, Data: data}
		if empty {
			return "no matches", sum, nil
		}
		return strings.Join(hits, "\n"), sum, nil
	}
	if len(q.Terms) == 0 {
		// Only stopwords or single characters. Matching on those is what made
		// every document a hit; say nothing was searched instead.
		data["note"] = "no searchable terms after dropping stopwords and single characters; nothing was searched"
		return finish()
	}

	ix, err := r.memoryIndex()
	var res memsearch.Result
	if err == nil {
		var reindexed bool
		var rep memsearch.ReindexReport
		reindexed, rep, err = ix.MaybeReindex()
		if err == nil {
			data["reindexed"] = reindexed
			if reindexed && rep.Partial {
				data["reindex_partial"] = true
			}
			res, err = ix.Search(q, memsearch.Options{Scope: scope, Max: a.MaxResults, Tags: a.Tags})
		}
		if age := ix.Age(); age >= 0 {
			data["index_age_sec"] = int64(age.Seconds())
		}
	}
	if err != nil {
		log.Printf("memory_search_degraded reason=%q", err.Error())
		data["engine"] = "linear"
		data["degraded"] = true
		data["degraded_reason"] = err.Error()
		hits, docs, scanned, rejected = r.memorySearchLinear(a, scope)
		return finish()
	}
	scanned, indexed, rejected = res.DocsInScope, res.DocsIndexed, res.Rejected
	if res.MatchExpr != "" {
		data["match_expr"] = res.MatchExpr
	}
	data["rung"] = res.Rung
	data["relaxed"] = res.Relaxed
	data["ladder_queries"] = res.LadderQueries
	maxIDF, meanIDF, _, distinctive := memsearch.Discrimination(res.TermStats)
	data["max_idf"] = maxIDF
	data["mean_idf"] = meanIDF
	data["term_df"] = termDFMap(res.TermStats)
	wouldGate := len(q.Terms) > 0 && !distinctive
	data["would_gate"] = wouldGate
	if wouldGate {
		data["gate_reason"] = "no term is distinctive"
	}

	ranked := res.Hits
	// Cap mode has to see past the page: incident B's answer was a title hit
	// at rank 11, which a top-3 slice would have dropped before the union.
	if mode == "cap" && wouldGate && a.MaxResults < memsearch.MaxMaxResults {
		wider, werr := ix.Search(q, memsearch.Options{Scope: scope, Max: memsearch.MaxMaxResults, Tags: a.Tags})
		if werr == nil {
			ranked = wider.Hits
		}
	}
	kept, droppedWeak, leader := applyJunkFloor(ranked)
	data["dropped_weak"] = droppedWeak
	data["leader_score"] = leader
	switch {
	case mode == "cap" && wouldGate:
		kept = applyGateCap(kept)
		if a.MaxResults > 0 && len(kept) > a.MaxResults {
			kept = preferTitleCap(kept, a.MaxResults)
		}
	case len(kept) > a.MaxResults:
		kept = preferTitleCap(kept, a.MaxResults)
	}
	spread, plateau := scoreSpread(kept)
	data["score_spread"] = spread
	data["plateau"] = plateau
	showBand := distinctive
	for _, h := range kept {
		norm := scoreNorm(h.Score, res.TermStats)
		line := h.Path + ": " + h.Excerpt
		if showBand {
			line = h.Path + ": " + scoreBand(norm) + " " + h.Excerpt
		}
		hits = append(hits, line)
		docs = append(docs, map[string]interface{}{
			"path":           h.Path,
			"kind":           h.Kind,
			"score":          h.Score,
			"score_norm":     norm,
			"title_hit":      h.TitleHit,
			"matched_phrase": h.MatchedPhrase,
			"matched_tokens": h.MatchedTerms,
			"doc_bytes":      h.SizeBytes,
		})
	}
	return finish()
}

func termDFMap(stats []memsearch.TermStat) map[string]any {
	out := map[string]any{}
	for _, st := range stats {
		out[st.Term] = map[string]any{
			"df":    st.DF,
			"share": st.Share,
			"idf":   st.IDF,
		}
	}
	return out
}

func scoreNorm(score float64, stats []memsearch.TermStat) float64 {
	var sum float64
	for _, st := range stats {
		sum += st.IDF
	}
	if sum <= 0 {
		return 0
	}
	n := math.Abs(score) / sum
	if n > 1 {
		return 1
	}
	return n
}

func scoreBand(norm float64) string {
	switch {
	case norm >= scoreBandStrong:
		return "[strong]"
	case norm >= scoreBandPartial:
		return "[partial]"
	default:
		return "[weak]"
	}
}

// scoreSpread is (|top1| - |topN|) / |top1| over the returned hits.
// plateau is a spread under 10%. Both are telemetry only.
func scoreSpread(hits []memsearch.Hit) (float64, bool) {
	if len(hits) == 0 {
		return 0, false
	}
	best := math.Abs(hits[0].Score)
	worst := best
	for _, h := range hits[1:] {
		a := math.Abs(h.Score)
		if a > best {
			best = a
		}
		if a < worst {
			worst = a
		}
	}
	if best == 0 {
		return 0, true
	}
	spread := (best - worst) / best
	return spread, spread < 0.10
}

// applyJunkFloor drops hits that are weak relative to the best score.
// The leader and every title hit stay. It does not apply max_results.
func applyJunkFloor(hits []memsearch.Hit) (kept []memsearch.Hit, dropped int, leader float64) {
	if len(hits) == 0 {
		return hits, 0, 0
	}
	leader = hits[0].Score
	for _, h := range hits[1:] {
		if h.Score < leader {
			leader = h.Score
		}
	}
	cutoff := leader * junkFactor
	for _, h := range hits {
		if h.TitleHit || h.Score <= leader || h.Score <= cutoff {
			kept = append(kept, h)
			continue
		}
		dropped++
	}
	return kept, dropped, leader
}

// preferTitleCap trims to max without discarding a title hit to make room
// for a non-title hit. Title hits beyond max are still dropped.
func preferTitleCap(hits []memsearch.Hit, max int) []memsearch.Hit {
	if max <= 0 || len(hits) <= max {
		return hits
	}
	titlesLeft := 0
	for _, h := range hits {
		if h.TitleHit {
			titlesLeft++
		}
	}
	if titlesLeft > max {
		titlesLeft = max
	}
	out := make([]memsearch.Hit, 0, max)
	takenTitles := 0
	for _, h := range hits {
		if len(out) >= max {
			break
		}
		if h.TitleHit {
			out = append(out, h)
			takenTitles++
			continue
		}
		if max-len(out) > titlesLeft-takenTitles {
			out = append(out, h)
		}
	}
	return out
}

// applyGateCap keeps the first gateCapBase hits and then every title hit
// that fell below that line, up to gateCapMax.
func applyGateCap(hits []memsearch.Hit) []memsearch.Hit {
	if len(hits) <= gateCapBase {
		return hits
	}
	out := append([]memsearch.Hit{}, hits[:gateCapBase]...)
	seen := map[string]bool{}
	for _, h := range out {
		seen[h.Path] = true
	}
	for _, h := range hits {
		if len(out) >= gateCapMax {
			break
		}
		if h.TitleHit && !seen[h.Path] {
			out = append(out, h)
			seen[h.Path] = true
		}
	}
	return out
}

func prependSearchNotes(out string, a memSearchArgs, sum *ResultSummary) string {
	if sum == nil || sum.Data == nil {
		return out
	}
	mode, _ := sum.Data["gate_mode"].(string)
	if mode != "advisory" && mode != "cap" {
		return out
	}
	if sum.Data["would_gate"] == true {
		if note := lowDiscriminationNote(sum.Data["term_df"], sum.Data["docs_indexed"]); note != "" {
			out = note + "\n" + out
		}
	}
	if sum.Data["negations_present"] == true {
		q := memsearch.BuildQuery(a.Query)
		if note := negationNote(q.Negations); note != "" {
			out = out + "\n" + note
		}
	}
	return out
}

func lowDiscriminationNote(termDF any, indexed any) string {
	m, ok := termDF.(map[string]any)
	if !ok || len(m) == 0 {
		return ""
	}
	n := asInt(indexed)
	worstTerm := ""
	worstShare := -1.0
	worstDF := 0
	for term, raw := range m {
		st, _ := raw.(map[string]any)
		share := asFloat(st["share"])
		if share > worstShare {
			worstShare = share
			worstTerm = term
			worstDF = asInt(st["df"])
		}
	}
	if worstTerm == "" {
		return ""
	}
	pct := worstShare * 100
	return fmt.Sprintf("low discrimination: no term is distinctive (%q in %d/%d notes, %.0f%%); add a specific name.", worstTerm, worstDF, n, pct)
}

func negationNote(negs []string) string {
	if len(negs) == 0 {
		return ""
	}
	quoted := make([]string, len(negs))
	for i, n := range negs {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	return fmt.Sprintf("negation present (%s) but the index cannot express NOT — verify the results.", strings.Join(quoted, ", "))
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	default:
		return 0
	}
}

// memoryIndex returns the search index, opening $MEMORY/memory-index.db on
// first use when main did not set MemIndex. A failed open is retried on the
// next search rather than cached.
func (r *Registry) memoryIndex() (*memsearch.Index, error) {
	r.memIndexMu.Lock()
	defer r.memIndexMu.Unlock()
	if r.MemIndex != nil {
		return r.MemIndex, nil
	}
	if strings.TrimSpace(r.Memory) == "" {
		return nil, fmt.Errorf("no memory root")
	}
	ix, err := memsearch.Open(r.Memory)
	if err != nil {
		return nil, err
	}
	if r.MemIndexMaxAge > 0 {
		ix.MaxAge = r.MemIndexMaxAge
	}
	r.MemIndex = ix
	return ix, nil
}

// MemoryIndex is the search index for the admin endpoint (nil when it cannot
// be opened; err says why).
func (r *Registry) MemoryIndex() (*memsearch.Index, error) {
	return r.memoryIndex()
}

// memorySearchLinear is the pre-v0.4.38 search, kept only as the degraded
// fallback when the index cannot be used. It is unranked and stops at
// max_results, so it can miss documents late in the tree; callers mark the
// result degraded.
func (r *Registry) memorySearchLinear(a memSearchArgs, scope string) (hits []string, docs []map[string]interface{}, scanned, rejected int) {
	docs = []map[string]interface{}{}
	q := strings.ToLower(a.Query)
	searchDir := func(sub string, limit int) {
		root := filepath.Join(r.Memory, sub)
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if !strings.HasSuffix(d.Name(), ".md") {
				return nil
			}
			if len(hits) >= limit {
				return fmt.Errorf("done")
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			scanned++
			text := string(data)
			low := strings.ToLower(text)
			matchedPhrase := strings.Contains(low, q)
			if !matchedPhrase {
				// keyword tokens
				ok := false
				for _, tok := range strings.Fields(q) {
					if strings.Contains(low, tok) {
						ok = true
						break
					}
				}
				if !ok {
					return nil
				}
			}
			// tags filter
			if len(a.Tags) > 0 {
				fm := text
				if i := strings.Index(text, "---"); i >= 0 {
					if j := strings.Index(text[i+3:], "---"); j >= 0 {
						fm = text[i : i+3+j]
					}
				}
				for _, tag := range a.Tags {
					if !strings.Contains(strings.ToLower(fm), strings.ToLower(tag)) {
						rejected++
						return nil
					}
				}
			}
			matchedTokens := make([]string, 0)
			for _, tok := range strings.Fields(q) {
				if strings.Contains(low, tok) {
					matchedTokens = append(matchedTokens, tok)
				}
			}
			rel, _ := filepath.Rel(r.Memory, p)
			// excerpt
			idx := strings.Index(low, strings.Fields(q)[0])
			if idx < 0 {
				idx = 0
			}
			start := idx - 40
			if start < 0 {
				start = 0
			}
			end := idx + 80
			if end > len(text) {
				end = len(text)
			}
			ex := strings.ReplaceAll(text[start:end], "\n", " ")
			hits = append(hits, fmt.Sprintf("%s: …%s…", rel, ex))
			docs = append(docs, map[string]interface{}{
				"path":           rel,
				"matched_phrase": matchedPhrase,
				"matched_tokens": matchedTokens,
				"doc_bytes":      len(data),
			})
			return nil
		})
	}
	if scope == "all" || scope == "session" {
		searchDir("session", a.MaxResults)
	}
	if len(hits) < a.MaxResults && (scope == "all" || scope == "daily") {
		searchDir("daily", a.MaxResults)
	}
	if len(hits) < a.MaxResults && (scope == "all" || scope == "knowledge") {
		searchDir("knowledge", a.MaxResults)
	}
	return hits, docs, scanned, rejected
}

type memFetchArgs struct {
	Path      string `json:"path"`
	Topic     string `json:"topic"`
	SessionID string `json:"session_id"`
	Heading   string `json:"heading"`
}

func (r *Registry) memoryFetch(argsJSON string) (string, error) {
	var a memFetchArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	var rel string
	switch {
	case a.Path != "":
		rel = a.Path
	case a.Topic != "":
		rel = filepath.Join("knowledge", slugify(a.Topic)+".md")
	case a.SessionID != "":
		rel = filepath.Join("session", a.SessionID+".md")
	default:
		return "", fmt.Errorf("path, topic, or session_id required")
	}
	abs, err := r.resolveMemory(rel)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	text := string(data)
	if strings.TrimSpace(a.Heading) == "" {
		return text, nil
	}
	section, ok := memsearch.SectionByHeading(text, a.Heading)
	if !ok {
		return fmt.Sprintf("no heading matching %q; returning the whole file\n%s", strings.TrimSpace(a.Heading), text), nil
	}
	return section, nil
}

type memWriteArgs struct {
	Topic   string   `json:"topic"`
	Content string   `json:"content"`
	Tags    []string `json:"tags"`
	Mode    string   `json:"mode"`
}

func (r *Registry) memoryWrite(argsJSON string) (string, error) {
	var a memWriteArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Topic) == "" || a.Content == "" {
		return "", fmt.Errorf("topic and content required")
	}
	slug := slugify(a.Topic)
	rel := filepath.Join("knowledge", slug+".md")
	// force under knowledge only
	abs, err := r.resolveMemory(rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", err
	}
	now := time.Now().Format(time.RFC3339)
	tags := strings.Join(a.Tags, ", ")
	body := fmt.Sprintf("---\ntopic: %q\ntags: [%s]\nupdated_at: %s\n---\n\n# %s\n\n%s\n",
		a.Topic, tags, now, a.Topic, a.Content)
	mode := strings.ToLower(a.Mode)
	if mode == "append" {
		if prev, err := os.ReadFile(abs); err == nil {
			body = string(prev) + "\n\n---\n\n" + a.Content + "\n"
		}
	}
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		return "", err
	}
	// A search right after the write should find it, not wait for the
	// reindex age to pass.
	r.memIndexMu.Lock()
	ix := r.MemIndex
	r.memIndexMu.Unlock()
	ix.Invalidate()
	return fmt.Sprintf("wrote knowledge/%s.md", slug), nil
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevDash = false
			continue
		}
		if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "note"
	}
	return out
}

func (r *Registry) skillRoots() []string {
	var roots []string
	if r.Memory != "" {
		roots = append(roots, filepath.Join(r.Memory, "skills"))
	}
	if r.Workspace != "" {
		roots = append(roots, filepath.Join(r.Workspace, ".marble", "skills"))
	}
	return roots
}

type skillSearchArgs struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results"`
}

func (r *Registry) skillSearch(argsJSON string) (string, error) {
	var a skillSearchArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	if a.MaxResults <= 0 {
		a.MaxResults = 20
	}
	q := strings.ToLower(a.Query)
	var lines []string
	for _, root := range r.skillRoots() {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			skillMD := filepath.Join(root, name, "SKILL.md")
			data, err := os.ReadFile(skillMD)
			desc := ""
			if err == nil {
				desc = firstParagraph(string(data))
			}
			hay := strings.ToLower(name + " " + desc)
			if q != "" && !strings.Contains(hay, q) {
				continue
			}
			rel := skillMD
			if strings.HasPrefix(skillMD, r.Memory) {
				rel, _ = filepath.Rel(r.Memory, skillMD)
				rel = "memory:" + rel
			} else if strings.HasPrefix(skillMD, r.Workspace) {
				rel, _ = filepath.Rel(r.Workspace, skillMD)
				rel = "workspace:" + rel
			}
			lines = append(lines, fmt.Sprintf("%s\t%s\t%s", name, rel, truncate(desc, 120)))
			if len(lines) >= a.MaxResults {
				break
			}
		}
	}
	if len(lines) == 0 {
		return "no skills found", nil
	}
	return strings.Join(lines, "\n"), nil
}

type skillLoadArgs struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
}

func (r *Registry) skillLoad(argsJSON string) (string, error) {
	var a skillLoadArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	if a.Name == "" {
		return "", fmt.Errorf("name is required")
	}
	ref := a.Ref
	if ref == "" {
		ref = "SKILL.md"
	}
	if strings.Contains(ref, "..") {
		return "", fmt.Errorf("invalid ref")
	}
	for _, root := range r.skillRoots() {
		p := filepath.Join(root, a.Name, ref)
		data, err := os.ReadFile(p)
		if err == nil {
			return string(data), nil
		}
	}
	return "", fmt.Errorf("skill %q not found", a.Name)
}

func firstParagraph(md string) string {
	// skip front matter
	s := md
	if strings.HasPrefix(s, "---") {
		if i := strings.Index(s[3:], "---"); i >= 0 {
			s = s[3+i+3:]
		}
	}
	s = strings.TrimSpace(s)
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return line
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

type attachArgs struct {
	Path   string `json:"path"`
	As     string `json:"as"`
	Inline *bool  `json:"inline"`
}

func (r *Registry) attachFile(argsJSON string, tc *TurnContext) (string, error) {
	var a attachArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	abs, err := r.resolve(a.Path)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return "", fmt.Errorf("cannot attach directory")
	}
	name := a.As
	if name == "" {
		name = filepath.Base(a.Path)
	}
	inline := true
	if a.Inline != nil {
		inline = *a.Inline
	}
	preview := ""
	if fi.Size() <= 1<<20 && inline {
		if data, err := os.ReadFile(abs); err == nil && utf8Printable(data) {
			preview = string(data)
			if len(preview) > 2000 {
				preview = preview[:2000] + "…"
			}
		} else {
			inline = false
		}
	} else if fi.Size() > 1<<20 {
		inline = false
	}
	att := Attachment{
		Path:    a.Path,
		Name:    name,
		Inline:  inline,
		Size:    fi.Size(),
		Preview: preview,
	}
	if tc != nil && tc.OnAttachment != nil {
		tc.OnAttachment(att)
	}
	return mustJSON(map[string]interface{}{
		"attached": true,
		"path":     a.Path,
		"name":     name,
		"inline":   inline,
		"size":     fi.Size(),
		"note":     "UI attachment only; not added to model context",
	}), nil
}

// messageAttach stores a chat-scoped attachment from a workspace path (ADR-0019).
func (r *Registry) messageAttach(argsJSON string, tc *TurnContext) (string, error) {
	var a struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Path) == "" {
		return "", fmt.Errorf("path is required")
	}
	if tc == nil || strings.TrimSpace(tc.SessionID) == "" {
		return "", fmt.Errorf("no current session")
	}
	// Store via session runner is injected as callback path — read workspace file then OnChatAttachment.
	// Tools package cannot import session; use path resolve under workspace.
	abs, err := r.resolve(a.Path)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return "", fmt.Errorf("cannot attach directory")
	}
	if fi.Size() > 8<<20 {
		return "", fmt.Errorf("file too large (max 8 MiB)")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	name := a.Name
	if name == "" {
		name = filepath.Base(a.Path)
	}
	// Sniff via simple extension; full sniff is on StageAttachment side if we had access.
	// Prefer OnChatAttachment with bytes staged through a hook if available.
	if r.StageChatAttachment != nil {
		id, mime, kind, err := r.StageChatAttachment(tc.SessionID, name, data, "")
		if err != nil {
			return "", err
		}
		preview := ""
		if kind == "document" && len(data) > 0 {
			preview = string(data)
			if len(preview) > 2048 {
				preview = preview[:2048] + "…"
			}
		}
		if tc.OnChatAttachment != nil {
			tc.OnChatAttachment(Attachment{
				Path: id, Name: name, Inline: kind == "image", Mime: mime, Size: fi.Size(), Preview: preview,
			})
		}
		return mustJSON(map[string]interface{}{
			"attached": true,
			"id":       id,
			"name":     name,
			"mime":     mime,
			"kind":     kind,
			"size":     fi.Size(),
			"preview":  preview,
			"note":     "chat attachment (durable); not re-injected as tool result to model",
		}), nil
	}
	return "", fmt.Errorf("message_attach not configured")
}

func utf8Printable(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	for i := 0; i < len(b) && i < 8192; i++ {
		if b[i] == 0 {
			return false
		}
	}
	return true
}

func (r *Registry) getContextUsage(tc *TurnContext) (string, error) {
	if tc == nil || tc.GetUsage == nil {
		return "", fmt.Errorf("context usage not available")
	}
	return mustJSON(tc.GetUsage()), nil
}

type compactArgs struct {
	Style     string `json:"style"`
	KeepLastN int    `json:"keep_last_n"`
}

func (r *Registry) sessionCompact(argsJSON string, tc *TurnContext) (string, error) {
	var a compactArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	if a.KeepLastN <= 0 {
		a.KeepLastN = 12
	}
	if tc == nil || tc.Compact == nil {
		return "", fmt.Errorf("session_compact not available in this context")
	}
	return tc.Compact(a.Style, a.KeepLastN)
}
