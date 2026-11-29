package memsearch

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func writeMD(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func openIndex(t *testing.T, root string) *Index {
	t.Helper()
	ix, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ix.Close() })
	return ix
}

func mustReindex(t *testing.T, ix *Index) ReindexReport {
	t.Helper()
	rep, err := ix.ReindexFull()
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func search(t *testing.T, ix *Index, query string, opt Options) Result {
	t.Helper()
	res, err := ix.Search(BuildQuery(query), opt)
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	return res
}

func TestMemIndexReindexIncremental(t *testing.T) {
	root := t.TempDir()
	writeMD(t, root, "session/a.md", "# A\n\nalpha")
	writeMD(t, root, "daily/2026-11-28.md", "# Daily\n\nbeta")
	writeMD(t, root, "knowledge/k.md", "---\ntopic: \"Kestrel\"\n---\n\n# Kestrel\n\ngamma")
	writeMD(t, root, "knowledge/notes.txt", "not markdown")
	ix := openIndex(t, root)

	first := mustReindex(t, ix)
	if first.Walked != 3 || first.Added != 3 || first.Touched != 3 || first.Partial {
		t.Fatalf("first %+v", first)
	}
	second := mustReindex(t, ix)
	if second.Touched != 0 || second.Added != 0 || second.Updated != 0 || second.Deleted != 0 || second.Unchanged != 3 {
		t.Fatalf("second reindex touched files: %+v", second)
	}

	// A changed file is re-read and re-indexed; the others are not.
	writeMD(t, root, "session/a.md", "# A\n\nalpha omega changed")
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(filepath.Join(root, "session", "a.md"), future, future); err != nil {
		t.Fatal(err)
	}
	third := mustReindex(t, ix)
	if third.Touched != 1 || third.Updated != 1 || third.Unchanged != 2 {
		t.Fatalf("third %+v", third)
	}
	if res := search(t, ix, "omega", Options{}); len(res.Hits) != 1 || res.Hits[0].Path != "session/a.md" {
		t.Fatalf("updated text not searchable: %+v", res.Hits)
	}
	st, err := ix.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if st.Docs != 3 || st.ByKind["session"] != 1 || st.ByKind["daily"] != 1 || st.ByKind["knowledge"] != 1 || st.AgeSec < 0 || st.LastReindexedAt == "" {
		t.Fatalf("stats %+v", st)
	}
}

func TestMemIndexDeletesMissingFiles(t *testing.T) {
	root := t.TempDir()
	writeMD(t, root, "session/keep.md", "kestrel keep")
	writeMD(t, root, "session/gone.md", "kestrel gone")
	ix := openIndex(t, root)
	mustReindex(t, ix)
	if res := search(t, ix, "kestrel", Options{}); len(res.Hits) != 2 {
		t.Fatalf("hits %+v", res.Hits)
	}
	if err := os.Remove(filepath.Join(root, "session", "gone.md")); err != nil {
		t.Fatal(err)
	}
	rep := mustReindex(t, ix)
	if rep.Deleted != 1 {
		t.Fatalf("report %+v", rep)
	}
	res := search(t, ix, "kestrel", Options{})
	if len(res.Hits) != 1 || res.Hits[0].Path != "session/keep.md" || res.DocsIndexed != 1 {
		t.Fatalf("deleted file still searchable: %+v", res)
	}
	// "gone" was only in the deleted file: the FTS row went with it.
	if res := search(t, ix, "gone", Options{}); len(res.Hits) != 0 {
		t.Fatalf("stale FTS row: %+v", res.Hits)
	}
}

func TestQueryBuilderQuotesFTS5Syntax(t *testing.T) {
	hostile := `foo" OR bar* NEAR(baz qux) AND -zap ^col:val "unterminated ( ) NOT`
	q := BuildQuery(hostile)
	if q.Expr == "" {
		t.Fatal("no expression")
	}
	// Every operand is a quoted string, optionally with a trailing * on the
	// last; the only bare words are the OR joins this builder writes.
	operand := regexp.MustCompile(`^"([^"]|"")*"\*?$`)
	parts := strings.Split(q.Expr, " OR ")
	for i, p := range parts {
		if !operand.MatchString(p) {
			t.Fatalf("operand %d %q is not a quoted literal (expr %s)", i, p, q.Expr)
		}
		if strings.HasSuffix(p, "*") && i != len(parts)-1 {
			t.Fatalf("prefix on non-last operand %q", p)
		}
	}
	for _, kw := range []string{"near", "col", "val", "foo", "bar", "zap"} {
		if !strings.Contains(q.Expr, `"`+kw+`"`) {
			t.Fatalf("%s should be a quoted literal term: %s", kw, q.Expr)
		}
	}
	if q.Phrase == "" || !operand.MatchString(q.Phrase) {
		t.Fatalf("phrase %q", q.Phrase)
	}
	// quoteFTS doubles embedded quotes, which is FTS5's only escape.
	if got := quoteFTS(`a"b`); got != `"a""b"` {
		t.Fatalf("quoteFTS %q", got)
	}

	// And the expressions run: no FTS5 syntax error, and NEAR is a word.
	root := t.TempDir()
	writeMD(t, root, "knowledge/near.md", "# Near\n\nthe cabin is near the lake")
	writeMD(t, root, "knowledge/other.md", "# Other\n\nnothing relevant")
	ix := openIndex(t, root)
	mustReindex(t, ix)
	res := search(t, ix, hostile, Options{})
	if len(res.Hits) != 1 || res.Hits[0].Path != "knowledge/near.md" {
		t.Fatalf("hostile query hits %+v", res.Hits)
	}
	for _, s := range []string{`"`, `*`, `NEAR`, `AND`, `-`, `^`, `"NEAR"`, `col:`, `(`, `a"b*`} {
		if _, err := ix.Search(BuildQuery(s), Options{}); err != nil {
			t.Fatalf("query %q broke out into FTS5 syntax: %v", s, err)
		}
	}
}

func TestSearchRanksRareTermAboveCommonTerm(t *testing.T) {
	root := t.TempDir()
	// "windows" is everywhere, as it was in the real store. The common-word
	// documents sort first and are longer on the common word.
	for i := 0; i < 40; i++ {
		writeMD(t, root, fmt.Sprintf("session/a%03d.md", i),
			"# Windows notes\n\nwindows windows windows: patched windows, rebooted windows.")
	}
	writeMD(t, root, "session/zz-rare.md", "# Release\n\nOn windows the installer needs SmartScreen reputation.")
	ix := openIndex(t, root)
	mustReindex(t, ix)
	res := search(t, ix, "windows smartscreen", Options{Max: 5})
	if len(res.Hits) == 0 || res.Hits[0].Path != "session/zz-rare.md" {
		t.Fatalf("rare-term doc must rank first: %+v", res.Hits)
	}
	if res.Hits[0].Score >= 0 {
		t.Fatalf("bm25 score should be negative: %v", res.Hits[0].Score)
	}
	for i := 1; i < len(res.Hits); i++ {
		if res.Hits[i].Score < res.Hits[i-1].Score {
			t.Fatalf("not best-first (ascending bm25): %+v", res.Hits)
		}
	}
	if !strings.Contains(strings.ToLower(res.Hits[0].Excerpt), "smartscreen") {
		t.Fatalf("excerpt should sit on the match: %q", res.Hits[0].Excerpt)
	}
}

func TestSearchTitleOutranksBody(t *testing.T) {
	root := t.TempDir()
	writeMD(t, root, "knowledge/a-body.md", "# Misc\n\nsome text that mentions kestrel once among other words here")
	writeMD(t, root, "knowledge/b-title.md", "# Kestrel\n\nsome text that mentions a bird once among other words here")
	ix := openIndex(t, root)
	mustReindex(t, ix)
	res := search(t, ix, "kestrel", Options{})
	if len(res.Hits) != 2 || res.Hits[0].Path != "knowledge/b-title.md" || !res.Hits[0].TitleHit || res.Hits[1].TitleHit {
		t.Fatalf("title weight: %+v", res.Hits)
	}
}

func TestSearchScopeAndTags(t *testing.T) {
	root := t.TempDir()
	writeMD(t, root, "session/s.md", "kestrel in a session")
	writeMD(t, root, "knowledge/tagged.md", "---\ntopic: \"x\"\ntags: [birds]\n---\n\nkestrel tagged")
	writeMD(t, root, "knowledge/untagged.md", "---\ntopic: \"y\"\ntags: [cars]\n---\n\nkestrel untagged")
	ix := openIndex(t, root)
	mustReindex(t, ix)
	res := search(t, ix, "kestrel", Options{Scope: "knowledge"})
	if len(res.Hits) != 2 || res.DocsInScope != 2 || res.DocsIndexed != 3 {
		t.Fatalf("scope %+v", res)
	}
	res = search(t, ix, "kestrel", Options{Scope: "all", Tags: []string{"Birds"}})
	if len(res.Hits) != 1 || res.Hits[0].Path != "knowledge/tagged.md" || res.Rejected != 2 {
		t.Fatalf("tags %+v", res)
	}
}

func TestSearchPhraseFirst(t *testing.T) {
	root := t.TempDir()
	writeMD(t, root, "knowledge/a.md", "# Signing\n\ntrusted people do signing, signing, signing of trusted things, trusted")
	writeMD(t, root, "knowledge/b.md", "# Notes\n\nwe moved to azure trusted signing last week")
	ix := openIndex(t, root)
	mustReindex(t, ix)
	res := search(t, ix, "trusted signing", Options{})
	if len(res.Hits) != 2 || res.Hits[0].Path != "knowledge/b.md" || !res.Hits[0].MatchedPhrase || res.Hits[1].MatchedPhrase {
		t.Fatalf("phrase first: %+v", res.Hits)
	}
}

func TestSearchPrefixOnLastTerm(t *testing.T) {
	root := t.TempDir()
	writeMD(t, root, "knowledge/a.md", "notarization of the dmg")
	ix := openIndex(t, root)
	mustReindex(t, ix)
	if res := search(t, ix, "dmg notariz", Options{}); len(res.Hits) != 1 {
		t.Fatalf("prefix: %+v", res.Hits)
	}
}

func TestMaybeReindexHonoursAgeAndInvalidate(t *testing.T) {
	root := t.TempDir()
	writeMD(t, root, "knowledge/a.md", "alpha")
	ix := openIndex(t, root)
	ix.MaxAge = time.Hour
	ran, _, err := ix.MaybeReindex()
	if err != nil || !ran {
		t.Fatalf("first search must index: ran=%v err=%v", ran, err)
	}
	writeMD(t, root, "knowledge/b.md", "kestrel")
	if ran, _, _ := ix.MaybeReindex(); ran {
		t.Fatal("fresh index reindexed before MaxAge")
	}
	ix.Invalidate()
	ran, rep, err := ix.MaybeReindex()
	if err != nil || !ran || rep.Added != 1 {
		t.Fatalf("invalidate: ran=%v rep=%+v err=%v", ran, rep, err)
	}
}

func TestReindexBudgetResumes(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 30; i++ {
		writeMD(t, root, fmt.Sprintf("session/f%02d.md", i), "kestrel")
	}
	ix := openIndex(t, root)
	// A budget already spent: the first file is read, the rest left.
	rep, err := ix.Reindex(time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Partial || rep.Remaining == 0 || rep.Touched+rep.Remaining != 30 {
		t.Fatalf("partial %+v", rep)
	}
	if !ix.stale() {
		t.Fatal("partial reindex must leave the index stale")
	}
	rep2 := mustReindex(t, ix)
	if rep2.Partial || rep2.Added != rep.Remaining {
		t.Fatalf("resume %+v after %+v", rep2, rep)
	}
}

func TestQueryBuilderNoDuplicateLastTerm(t *testing.T) {
	q := BuildQuery("alpha beta gamma")
	if q.Expr != `"alpha" OR "beta" OR "gamma"*` {
		t.Fatalf("expr %s", q.Expr)
	}
	if strings.Count(q.Expr, `"gamma"`) != 1 {
		t.Fatalf("last term emitted more than once: %s", q.Expr)
	}
	if strings.Contains(q.Expr, `"gamma" OR "gamma"*`) || strings.Contains(q.Expr, `"gamma"* OR`) {
		t.Fatalf("duplicate last term: %s", q.Expr)
	}
	// Word order must not change the set of phrases, only which term is the prefix.
	rev := BuildQuery("gamma beta alpha")
	if rev.Expr != `"gamma" OR "beta" OR "alpha"*` {
		t.Fatalf("reversed expr %s", rev.Expr)
	}
}

func TestQueryBuilderPreservesNegations(t *testing.T) {
	words := []string{"not", "no", "never", "without", "except", "unless", "cannot", "nor", "none"}
	q := BuildQuery("the " + strings.Join(words, " ") + " signing")
	got := map[string]bool{}
	for _, term := range q.Terms {
		got[term] = true
	}
	for _, w := range words {
		if !got[w] {
			t.Fatalf("%q dropped from terms: %+v", w, q)
		}
		for _, d := range q.Dropped {
			if d == w {
				t.Fatalf("%q listed as a stopword: %+v", w, q.Dropped)
			}
		}
		if !strings.Contains(q.Expr, `"`+w+`"`) {
			t.Fatalf("%q not in expr %s", w, q.Expr)
		}
	}
	if !got["signing"] {
		t.Fatalf("content term missing: %+v", q.Terms)
	}
	if len(q.Negations) != len(words) {
		t.Fatalf("negations %+v", q.Negations)
	}
	// Quoted, so FTS5 NOT is not an operator.
	if strings.Contains(q.Expr, " NOT ") {
		t.Fatalf("bare NOT in %s", q.Expr)
	}
}

func TestQueryBuilderLadderAndBeforeOr(t *testing.T) {
	q := BuildQuery("red blue")
	if q.AndExpr() != `"red" AND "blue"*` {
		t.Fatalf("and expr %s", q.AndExpr())
	}
	if q.OrExpr() != `"red" OR "blue"*` {
		t.Fatalf("or expr %s", q.OrExpr())
	}
	if q.AllButOneExpr("red") != `"blue"*` {
		t.Fatalf("all-but-one %s", q.AllButOneExpr("red"))
	}

	root := t.TempDir()
	for i := 0; i < 3; i++ {
		writeMD(t, root, fmt.Sprintf("knowledge/both-%d.md", i), "red blue together")
	}
	for i := 0; i < 50; i++ {
		writeMD(t, root, fmt.Sprintf("session/red-%02d.md", i), "red only here")
	}
	ix := openIndex(t, root)
	mustReindex(t, ix)

	res := search(t, ix, "red blue", Options{})
	if res.Rung != "and" || res.Relaxed || res.LadderQueries != 1 || len(res.Hits) != 3 {
		t.Fatalf("and rung should stop at the 3 co-occurrences: %+v hits=%d", res, len(res.Hits))
	}
	for _, h := range res.Hits {
		if !strings.Contains(h.Path, "both-") {
			t.Fatalf("or-only doc leaked into and rung: %+v", res.Hits)
		}
	}

	// Two co-occurrences is short of the ladder's enough-count, so the next
	// rung drops the common term and keeps the rarer one.
	if err := os.Remove(filepath.Join(root, "knowledge", "both-2.md")); err != nil {
		t.Fatal(err)
	}
	writeMD(t, root, "knowledge/blue-only-a.md", "blue alone")
	writeMD(t, root, "knowledge/blue-only-b.md", "blue alone too")
	mustReindex(t, ix)
	res = search(t, ix, "red blue", Options{})
	if res.Rung != "all-but-one" || !res.Relaxed || len(res.Hits) < ladderGoodEnough {
		t.Fatalf("all-but-one: rung=%s relaxed=%v hits=%d expr=%s", res.Rung, res.Relaxed, len(res.Hits), res.MatchExpr)
	}
	for _, h := range res.Hits {
		if strings.Contains(h.Path, "red-") {
			t.Fatalf("common-only doc returned on all-but-one: %+v", res.Hits)
		}
	}

	// No document contains both terms: the ladder reaches OR.
	root2 := t.TempDir()
	for i := 0; i < 10; i++ {
		writeMD(t, root2, fmt.Sprintf("session/r%d.md", i), "red paint")
	}
	writeMD(t, root2, "knowledge/b.md", "blue paint")
	ix2 := openIndex(t, root2)
	mustReindex(t, ix2)
	res = search(t, ix2, "red blue", Options{Max: 5})
	if res.Rung != "or" || !res.Relaxed || len(res.Hits) == 0 {
		t.Fatalf("or rung: %+v hits=%d", res, len(res.Hits))
	}
	if res.LadderQueries < 2 {
		t.Fatalf("ladder_queries %d", res.LadderQueries)
	}
	if z := search(t, ix2, "zzzzqqqq", Options{}); len(z.Hits) != 0 || z.Rung == "" {
		t.Fatalf("empty query should be zero hits, got %+v", z)
	}
}

func TestTermStatsAndDiscrimination(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 10; i++ {
		writeMD(t, root, fmt.Sprintf("knowledge/c%d.md", i), "commonword appears in every note")
	}
	writeMD(t, root, "knowledge/rare.md", "commonword and rareword together")
	ix := openIndex(t, root)
	mustReindex(t, ix)

	stats, err := ix.TermStats([]string{"commonword", "rareword"})
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 2 || stats[0].N != 11 {
		t.Fatalf("stats %+v", stats)
	}
	byTerm := map[string]TermStat{}
	for _, st := range stats {
		byTerm[st.Term] = st
	}
	// Brute-force df from mem_doc, the check that MATCH counts the same rows.
	for _, term := range []string{"commonword", "rareword"} {
		var brute int
		err := ix.sql.QueryRow(`SELECT COUNT(*) FROM mem_doc WHERE instr(lower(body), ?) > 0`, term).Scan(&brute)
		if err != nil {
			t.Fatal(err)
		}
		st := byTerm[term]
		if st.DF != brute {
			t.Fatalf("%s df %d brute %d", term, st.DF, brute)
		}
		wantShare := float64(st.DF) / float64(st.N)
		if st.Share != wantShare {
			t.Fatalf("%s share %v want %v", term, st.Share, wantShare)
		}
		wantIDF := ftsIDF(st.N, st.DF)
		if st.IDF != wantIDF {
			t.Fatalf("%s idf %v want %v", term, st.IDF, wantIDF)
		}
	}
	if byTerm["commonword"].DF != 11 || byTerm["rareword"].DF != 1 {
		t.Fatalf("df %+v", byTerm)
	}
	// commonword is in every doc, so FTS5 clamps its IDF.
	if byTerm["commonword"].IDF != 1e-6 {
		t.Fatalf("common idf %v", byTerm["commonword"].IDF)
	}

	maxIDF, meanIDF, minShare, distinctive := Discrimination(stats)
	if !distinctive || minShare != byTerm["rareword"].Share {
		t.Fatalf("rare term should be distinctive: max=%v mean=%v min=%v ok=%v", maxIDF, meanIDF, minShare, distinctive)
	}
	if maxIDF != byTerm["rareword"].IDF {
		t.Fatalf("max idf %v", maxIDF)
	}
	wantMean := (byTerm["commonword"].IDF + byTerm["rareword"].IDF) / 2
	if meanIDF != wantMean {
		t.Fatalf("mean %v want %v", meanIDF, wantMean)
	}

	onlyCommon, err := ix.TermStats([]string{"commonword"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, commonDistinct := Discrimination(onlyCommon)
	if commonDistinct {
		t.Fatalf("a term in every note is not distinctive: %+v", onlyCommon)
	}
	if onlyCommon[0].Share < DiscriminationShare {
		t.Fatalf("fixture share %v should be above %v", onlyCommon[0].Share, DiscriminationShare)
	}
	// The IDF cutoff comes from N. It is not a hardcoded constant.
	if IDFThreshold(11) != ftsIDFFloat(11, DiscriminationShare*11) {
		t.Fatalf("threshold %v", IDFThreshold(11))
	}
	if _, _, _, ok := Discrimination(nil); ok {
		t.Fatal("empty stats are not distinctive")
	}
}

func TestPorterStemmingMatchesInflections(t *testing.T) {
	root := t.TempDir()
	// The document contains "signed" and not "signing". Porter must still find it.
	writeMD(t, root, "knowledge/only.md", "signed")
	ix := openIndex(t, root)
	mustReindex(t, ix)
	var ddl string
	if err := ix.sql.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'mem_fts'`).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ddl, "porter unicode61 remove_diacritics 2") {
		t.Fatalf("tokenizer: %s", ddl)
	}
	res := search(t, ix, "signing", Options{})
	if len(res.Hits) != 1 || res.Hits[0].Path != "knowledge/only.md" {
		t.Fatalf("query signing: %+v", res.Hits)
	}
	if strings.Contains(strings.ToLower(res.Hits[0].Excerpt), "signing") {
		t.Fatalf("fixture contained the query word: %q", res.Hits[0].Excerpt)
	}
}

func TestExcerptIsHeadingScopedAndLongerThanSnippet(t *testing.T) {
	sentence := "The installer is signed so SmartScreen stays quiet."
	// Thirty tokens of padding sit between the heading and the match, which
	// is more than snippetTokens, so the FTS snippet cannot reach the heading.
	padding := strings.Repeat("extra ", 30)
	body := "# Guide\n\n## Azure Trusted Signing\n\n" + padding + sentence + "\n"
	root := t.TempDir()
	writeMD(t, root, "knowledge/signing.md", body)
	ix := openIndex(t, root)
	mustReindex(t, ix)
	res := search(t, ix, "smartscreen", Options{})
	if len(res.Hits) != 1 {
		t.Fatalf("hits %+v", res.Hits)
	}
	ex := res.Hits[0].Excerpt
	if !strings.Contains(ex, "Azure Trusted Signing") {
		t.Fatalf("excerpt missing heading: %q", ex)
	}
	if !strings.Contains(ex, sentence) {
		t.Fatalf("excerpt missing match sentence: %q", ex)
	}
	if len(ex) > ExcerptMaxChars {
		t.Fatalf("excerpt len %d", len(ex))
	}
	var snip string
	err := ix.sql.QueryRow(
		`SELECT snippet(mem_fts, 3, '', '', '…', ?) FROM mem_fts WHERE mem_fts MATCH ? LIMIT 1`,
		snippetTokens, `"smartscreen"`,
	).Scan(&snip)
	if err != nil {
		t.Fatal(err)
	}
	snip = oneLine(snip)
	if strings.Contains(snip, "Azure Trusted Signing") {
		t.Fatalf("fixture: snippet already has the heading, so it is not a narrower window: %q", snip)
	}
	if len(ex) <= len(snip) {
		t.Fatalf("excerpt (%d) not longer than snippet (%d): %q vs %q", len(ex), len(snip), ex, snip)
	}
}

func TestParseDocHeadings(t *testing.T) {
	text := "---\ntopic: \"Release Signing\"\ntags: [a]\n---\n\n# Top\n\n## Windows\n\n```sh\n# not a heading\n```\n\n### EV cert ###\n#nospace\n"
	d := ParseDoc("knowledge/x.md", text)
	if d.Title != "Release Signing" {
		t.Fatalf("title %q", d.Title)
	}
	if d.Headings != "Top > Windows > EV cert" {
		t.Fatalf("headings %q", d.Headings)
	}
	if ParseDoc("session/abc.md", "no headings").Title != "abc" {
		t.Fatal("filename title")
	}
	if ParseDoc("session/abc.md", "## Sub\n# Main\n").Title != "Main" {
		t.Fatal("first H1 title")
	}
}
