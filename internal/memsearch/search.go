package memsearch

import (
	"fmt"
	"strings"
	"time"
)

// BM25 column weights, one per mem_fts column in declaration order,
// including the UNINDEXED path. A title hit counts 12× a body hit and a
// heading hit 6×.
const (
	WeightPath     = 0.0
	WeightTitle    = 12.0
	WeightHeadings = 6.0
	WeightBody     = 1.0
)

const (
	// DefaultMaxResults is memory_search's default result count.
	DefaultMaxResults = 10
	// MaxMaxResults caps max_results. Ranked results are worth more few
	// than many, and each one costs prompt tokens.
	MaxMaxResults = 25
	// snippetTokens is the excerpt window around the best body match.
	// Heading-scoped excerpts fall back to this when no match position is found.
	snippetTokens = 20
	// tagScanLimit is how many ranked rows are read when a tag filter will
	// discard some of them after the query.
	tagScanLimit = 1000
	// ladderGoodEnough is the hit count at which a relaxation rung is
	// specific enough to stop widening. The ladder runs AND, then
	// all-but-one, then OR, and stops at the first rung with at least this
	// many hits.
	ladderGoodEnough = 3
)

// ClampMaxResults applies the default and the 1..25 range.
func ClampMaxResults(n int) int {
	if n <= 0 {
		return DefaultMaxResults
	}
	if n > MaxMaxResults {
		return MaxMaxResults
	}
	return n
}

// Options narrow a search.
type Options struct {
	Scope string   // "", "all", "session", "daily", "knowledge"
	Max   int      // already clamped by the caller; <=0 uses the default
	Tags  []string // every tag must appear in the file's front matter
}

// Hit is one ranked document.
type Hit struct {
	Path          string
	Kind          string
	Title         string
	SizeBytes     int64
	Score         float64 // bm25: negative, more negative is better
	Excerpt       string  // snippet() around the best body match, one line
	TitleHit      bool    // a content term is in the title
	MatchedPhrase bool    // the whole query matched as a phrase
	MatchedTerms  []string
}

// Result is a ranked search outcome plus what the caller logs.
type Result struct {
	Hits          []Hit
	DocsInScope   int
	DocsIndexed   int
	Rejected      int    // dropped by the tag filter
	Rung          string // "and", "all-but-one", or "or"
	Relaxed       bool   // Rung != "and"
	LadderQueries int    // MATCH queries the ladder ran
	MatchExpr     string // expression of the rung that supplied the hits
	TermStats     []TermStat
}

func scopeKind(scope string) string {
	s := strings.ToLower(strings.TrimSpace(scope))
	if s == "all" {
		return ""
	}
	return s
}

// Search ranks documents for q. A relaxation ladder runs AND, then
// all-but-one (drop the lowest-IDF term), then OR, and stops at the first
// rung that returns at least ladderGoodEnough hits. Phrase matches stay
// first inside that result; the phrase is not a gate. A query with no
// content terms returns no hits; there is no unranked fallback here.
func (ix *Index) Search(q Query, opt Options) (Result, error) {
	var res Result
	kind := scopeKind(opt.Scope)
	max := ClampMaxResults(opt.Max)
	inScope, total, err := ix.countDocs(kind)
	if err != nil {
		return res, err
	}
	res.DocsInScope, res.DocsIndexed = inScope, total
	if len(q.Terms) == 0 {
		return res, nil
	}
	stats, err := ix.TermStats(q.Terms)
	if err != nil {
		return res, err
	}
	res.TermStats = stats

	fetch := max
	if fetch < ladderGoodEnough {
		fetch = ladderGoodEnough
	}
	if len(opt.Tags) > 0 {
		fetch = tagScanLimit
	}

	phraseSet := map[string]bool{}
	if q.Phrase != "" {
		ph, err := ix.query(q.Phrase, kind, fetch, q.Terms)
		if err != nil {
			return res, err
		}
		for _, h := range ph {
			phraseSet[h.Path] = true
		}
	}

	type rung struct {
		name string
		expr string
	}
	rungs := []rung{{name: "and", expr: q.AndExpr()}}
	if len(q.Terms) >= 2 {
		if expr := q.AllButOneExpr(lowestIDFTerm(q.Terms, stats)); expr != "" {
			rungs = append(rungs, rung{name: "all-but-one", expr: expr})
		}
	}
	if or := q.OrExpr(); or != "" {
		rungs = append(rungs, rung{name: "or", expr: or})
	}

	var chosen []rawHit
	chosenName := "and"
	chosenExpr := q.AndExpr()
	seenExpr := map[string]bool{}
	for _, rg := range rungs {
		if rg.expr == "" || seenExpr[rg.expr] {
			continue
		}
		seenExpr[rg.expr] = true
		hits, err := ix.query(rg.expr, kind, fetch, q.Terms)
		if err != nil {
			return res, err
		}
		res.LadderQueries++
		chosen = hits
		chosenName = rg.name
		chosenExpr = rg.expr
		kept := 0
		for _, h := range hits {
			if len(opt.Tags) > 0 && !hasTags(h.body, opt.Tags) {
				continue
			}
			kept++
		}
		if kept >= ladderGoodEnough {
			break
		}
	}
	res.Rung = chosenName
	res.Relaxed = chosenName != "and"
	res.MatchExpr = chosenExpr

	var phraseFirst []rawHit
	var rest []rawHit
	for _, h := range chosen {
		if phraseSet[h.Path] {
			h.MatchedPhrase = true
			phraseFirst = append(phraseFirst, h)
		} else {
			rest = append(rest, h)
		}
	}
	for _, h := range append(phraseFirst, rest...) {
		if len(res.Hits) >= max {
			break
		}
		if len(opt.Tags) > 0 && !hasTags(h.body, opt.Tags) {
			res.Rejected++
			continue
		}
		h.MatchedTerms = matchedTerms(q.Terms, h.Title, h.headings, h.body)
		h.TitleHit = titleHit(q.Terms, h.Title)
		res.Hits = append(res.Hits, h.Hit)
	}
	return res, nil
}

type rawHit struct {
	Hit
	headings string
	body     string
}

func (ix *Index) query(expr, kind string, limit int, terms []string) ([]rawHit, error) {
	sqlText := fmt.Sprintf(`
		SELECT d.path, d.kind, d.title, d.headings, d.body, d.size_bytes,
		       bm25(mem_fts, %g, %g, %g, %g) AS score,
		       snippet(mem_fts, 3, '', '', '…', %d)
		FROM mem_fts JOIN mem_doc d ON d.id = mem_fts.rowid
		WHERE mem_fts MATCH ?
		  AND (? = '' OR d.kind = ?)
		ORDER BY score ASC, d.path ASC
		LIMIT ?`, WeightPath, WeightTitle, WeightHeadings, WeightBody, snippetTokens)
	rows, err := ix.sql.Query(sqlText, expr, kind, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rawHit
	for rows.Next() {
		var h rawHit
		var snip string
		if err := rows.Scan(&h.Path, &h.Kind, &h.Title, &h.headings, &h.body, &h.SizeBytes, &h.Score, &snip); err != nil {
			return nil, err
		}
		if ex, ok := headingExcerpt(h.body, terms); ok {
			h.Excerpt = ex
		} else {
			h.Excerpt = oneLine(snip)
			if h.Excerpt == "" {
				h.Excerpt = oneLine(h.Title)
			}
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.Trim(s, "…")
}

func frontMatter(text string) string {
	if i := strings.Index(text, "---"); i >= 0 {
		if j := strings.Index(text[i+3:], "---"); j >= 0 {
			return text[i : i+3+j]
		}
	}
	return text
}

// hasTags keeps the filter the linear search used: each tag, lowercased,
// must be a substring of the front matter.
func hasTags(body string, tags []string) bool {
	fm := strings.ToLower(frontMatter(body))
	for _, tag := range tags {
		if !strings.Contains(fm, strings.ToLower(tag)) {
			return false
		}
	}
	return true
}

func tokenSet(parts ...string) map[string]bool {
	set := map[string]bool{}
	for _, p := range parts {
		for _, t := range Tokenize(p) {
			set[t] = true
		}
	}
	return set
}

func matchedTerms(terms []string, parts ...string) []string {
	set := tokenSet(parts...)
	out := []string{}
	for _, t := range terms {
		if set[t] {
			out = append(out, t)
		}
	}
	return out
}

func titleHit(terms []string, title string) bool {
	set := tokenSet(title)
	for _, t := range terms {
		if set[t] {
			return true
		}
	}
	return false
}

// Age is how long ago the last complete reindex finished; -1s when never.
func (ix *Index) Age() time.Duration {
	last := ix.LastReindexed()
	if last.IsZero() {
		return -time.Second
	}
	return time.Since(last)
}
