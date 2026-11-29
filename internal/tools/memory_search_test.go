package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rendicott/marble/internal/memsearch"
)

func seedMD(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func memRegistry(t *testing.T, root string) *Registry {
	t.Helper()
	r := &Registry{Memory: root, Workspace: t.TempDir(), MaxResultChars: 100000}
	t.Cleanup(func() {
		if r.MemIndex != nil {
			_ = r.MemIndex.Close()
		}
	})
	return r
}

func runSearch(t *testing.T, r *Registry, args map[string]any) (string, *ResultSummary) {
	t.Helper()
	b, _ := json.Marshal(args)
	out, sum, err := r.memorySearch(string(b))
	if err != nil {
		t.Fatalf("memory_search %s: %v", b, err)
	}
	if sum == nil {
		t.Fatal("nil summary")
	}
	return out, sum
}

func hitPaths(out string) []string {
	if out == "no matches" {
		return nil
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		// Policy notes share the ": " separator with hit lines.
		if strings.HasPrefix(line, "low discrimination:") || strings.HasPrefix(line, "negation present") || strings.HasPrefix(line, "[degraded:") || strings.HasPrefix(line, "no heading matching") {
			continue
		}
		if p, _, ok := strings.Cut(line, ": "); ok {
			paths = append(paths, p)
		}
	}
	return paths
}

// TestSearchReachesDeepCorpusPath is the regression test for the v0.4.37
// failure: the linear walk stopped once max_results files matched any token,
// so a document late in the tree was never opened. Here 210 documents sort
// ahead of the only one that answers the query, and every one of them
// contains a query word.
func TestSearchReachesDeepCorpusPath(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 210; i++ {
		seedMD(t, root, fmt.Sprintf("session/a%04d.md", i),
			fmt.Sprintf("# Session %d\n\nRan the windows build again; windows updates applied.\n", i))
	}
	seedMD(t, root, "knowledge/zzzz-last.md", "# Release signing\n\nThe windows installer is signed with Azure Trusted Signing.\n")
	r := memRegistry(t, root)

	out, sum := runSearch(t, r, map[string]any{"query": "windows azure trusted signing", "max_results": 5})
	paths := hitPaths(out)
	if len(paths) == 0 || paths[0] != "knowledge/zzzz-last.md" {
		t.Fatalf("deep doc not returned first; got %v\n%s", paths, out)
	}
	if sum.Data["docs_scanned"] != 211 || sum.Data["docs_indexed"] != 211 {
		t.Fatalf("scanned %v indexed %v", sum.Data["docs_scanned"], sum.Data["docs_indexed"])
	}
	// Alphabetically last across the whole store, too.
	seedMD(t, root, "session/zzzz-deepest.md", "kestrel\n")
	r.MemIndex.Invalidate()
	out, _ = runSearch(t, r, map[string]any{"query": "kestrel"})
	if p := hitPaths(out); len(p) != 1 || p[0] != "session/zzzz-deepest.md" {
		t.Fatalf("deepest session file: %v", p)
	}
}

// TestMemorySearchAzureTrustedSigningBaseline replays session 0whdf247x5:
// 33 calls, none of which surfaced the three Azure Trusted Signing notes at
// ranks 183/193/196 of 223. One call must now put one of them in the top 5.
func TestMemorySearchAzureTrustedSigningBaseline(t *testing.T) {
	root := t.TempDir()
	fillers := []string{
		"# Session\n\nDebugged the windows terminal profile. Every event in the windows event log was noise.\n",
		"# Session\n\nRenewed the TLS certificate for the windows host behind tailscale; windows needed a reboot.\n",
		"# Session\n\nSet up git commit signing with ssh keys. Checked windows line endings.\n",
		"# Session\n\nwindows windows windows: the windows VM, the windows share, the windows path.\n",
		"# Session\n\nPlay Console upload; the Android signing key and the upload certificate were rotated.\n",
		"# Session\n\nEvery evening the cron job runs; events are batched. Windows clients poll.\n",
	}
	for i := 0; i < 200; i++ {
		// 0wa…–0wf… sort ahead of the answers, as in the real store.
		seedMD(t, root, fmt.Sprintf("session/0w%c%04d.md", 'a'+rune(i%6), i), fillers[i%len(fillers)])
	}
	for i := 0; i < 20; i++ {
		seedMD(t, root, fmt.Sprintf("session/0wz%04d.md", i), fillers[i%len(fillers)])
	}
	seedMD(t, root, "session/0wgd6wmss3.md", "# Windows code signing\n\nUser asked how to stop the SmartScreen warning on the windows installer. "+
		"Options: an EV certificate, or Azure Trusted Signing (cheaper, builds reputation with Microsoft). Chose Azure Trusted Signing.\n")
	seedMD(t, root, "session/0wggw9ty7a.md", "# Azure Trusted Signing setup\n\nCreated the Trusted Signing account and certificate profile; "+
		"signtool with the dlib signs the windows binaries in CI. SmartScreen reputation should follow.\n")
	seedMD(t, root, "session/0wghsjyc0c.md", "# Release\n\nWired Azure Trusted Signing into the release workflow for the windows build. "+
		"No EV certificate purchase needed.\n")
	answers := map[string]bool{
		"session/0wgd6wmss3.md": true,
		"session/0wggw9ty7a.md": true,
		"session/0wghsjyc0c.md": true,
	}
	r := memRegistry(t, root)

	out, sum := runSearch(t, r, map[string]any{"query": "windows signing certificate SmartScreen EV"})
	paths := hitPaths(out)
	top := paths
	if len(top) > 5 {
		top = top[:5]
	}
	found := false
	for _, p := range top {
		if answers[p] {
			found = true
		}
	}
	if !found {
		t.Fatalf("none of the Azure Trusted Signing notes in the top 5 of one call: %v", paths)
	}
	if sum.Data["max_results"] != memsearch.DefaultMaxResults || len(paths) > memsearch.DefaultMaxResults {
		t.Fatalf("max_results %v, %d hits", sum.Data["max_results"], len(paths))
	}
	if sum.Data["docs_scanned"] != 223 {
		t.Fatalf("docs_scanned %v want all 223", sum.Data["docs_scanned"])
	}
}

func TestQueryBuilderDropsStopwords(t *testing.T) {
	q := memsearch.BuildQuery("Is the a of it, to: a I")
	if q.Expr != "" || q.Phrase != "" || len(q.Terms) != 0 {
		t.Fatalf("stopword-only query built an expression: %+v", q)
	}
	for _, w := range []string{"is", "the", "a", "of", "it", "to", "i"} {
		found := false
		for _, d := range q.Dropped {
			found = found || d == w
		}
		if !found {
			t.Fatalf("%q not reported dropped: %v", w, q.Dropped)
		}
	}
	mixed := memsearch.BuildQuery("the windows of signing")
	if strings.Join(mixed.Terms, ",") != "windows,signing" || strings.Contains(mixed.Expr, `"the"`) || strings.Contains(mixed.Expr, `"of"`) {
		t.Fatalf("mixed %+v", mixed)
	}

	// End to end: every document contains "the"; a token-OR scan would
	// return all of them. The answer is no matches.
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		seedMD(t, root, fmt.Sprintf("knowledge/k%d.md", i), "the cat is on the mat and it was that")
	}
	r := memRegistry(t, root)
	out, sum := runSearch(t, r, map[string]any{"query": "is the a of it"})
	if out != "no matches" || !sum.Empty || sum.Hits != 0 {
		t.Fatalf("stopword-only: %q %+v", out, sum)
	}
	if sum.Data["match_expr"] != "" || sum.Data["note"] == nil {
		t.Fatalf("summary %+v", sum.Data)
	}
	if d, _ := sum.Data["stopwords_dropped"].([]string); len(d) != 5 {
		t.Fatalf("stopwords_dropped %v", sum.Data["stopwords_dropped"])
	}
}

func TestSearchNoMatchSaysNoMatch(t *testing.T) {
	root := t.TempDir()
	seedMD(t, root, "knowledge/a.md", "# Alpha\n\nnothing to see")
	seedMD(t, root, "session/b.md", "beta session")
	r := memRegistry(t, root)
	out, sum := runSearch(t, r, map[string]any{"query": "kestrel zeppelin"})
	if out != "no matches" || !sum.Empty || sum.Hits != 0 || sum.Data["empty"] != true || sum.Data["hit_count"] != 0 {
		t.Fatalf("got %q %+v", out, sum)
	}
	if sum.Data["degraded"] != false || sum.Data["engine"] != "fts5" {
		t.Fatalf("summary %+v", sum.Data)
	}
	if hits := r.MemoryHits("kestrel zeppelin", 5); hits != nil {
		t.Fatalf("MemoryHits %v", hits)
	}
}

func TestMemorySearchDegradesVisiblyWhenIndexUnavailable(t *testing.T) {
	root := t.TempDir()
	seedMD(t, root, "knowledge/a.md", "# Alpha\n\nkestrel nests")
	// A directory where the index file belongs: SQLite cannot open it.
	if err := os.MkdirAll(filepath.Join(root, "memory-index.db"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := memRegistry(t, root)
	out, sum := runSearch(t, r, map[string]any{"query": "kestrel"})
	if !strings.HasPrefix(out, memSearchDegradedNote+"\n") || !strings.Contains(out, "knowledge/a.md: ") {
		t.Fatalf("degraded text must say so and still answer: %q", out)
	}
	if sum.Data["degraded"] != true || sum.Data["engine"] != "linear" || sum.Data["degraded_reason"] == "" || sum.Hits != 1 {
		t.Fatalf("summary %+v", sum.Data)
	}
	// The tool-log row stores this summary as JSON.
	b, _ := json.Marshal(sum)
	if !strings.Contains(string(b), `"degraded":true`) {
		t.Fatalf("summary json %s", b)
	}
	out, sum = runSearch(t, r, map[string]any{"query": "zeppelin"})
	if out != memSearchDegradedNote+"\nno matches" || !sum.Empty {
		t.Fatalf("degraded empty: %q", out)
	}
	// The subprocess-context path gets hits without the note line.
	if hits := r.MemoryHits("kestrel", 5); len(hits) != 1 || !strings.HasPrefix(hits[0], "knowledge/a.md: ") {
		t.Fatalf("MemoryHits %v", hits)
	}
}

func TestMemorySearchSummaryKeys(t *testing.T) {
	root := t.TempDir()
	seedMD(t, root, "knowledge/a.md", "# Kestrel\n\nkestrel nests")
	r := memRegistry(t, root)
	_, sum := runSearch(t, r, map[string]any{"query": "the kestrel", "max_results": 99})
	// v0.4.35 keys the stats endpoint and audit scripts read: kept.
	for _, k := range []string{"query", "scope", "max_results", "docs", "hit_count", "empty", "search_ms", "docs_scanned", "docs_rejected_tags", "tags", "since", "until"} {
		if _, ok := sum.Data[k]; !ok {
			t.Fatalf("missing existing key %q", k)
		}
	}
	for _, k := range []string{"match_expr", "phrase_expr", "hits", "docs_indexed", "index_age_sec", "reindexed", "stopwords_dropped", "degraded", "engine"} {
		if _, ok := sum.Data[k]; !ok {
			t.Fatalf("missing new key %q", k)
		}
	}
	if sum.Data["max_results"] != memsearch.MaxMaxResults {
		t.Fatalf("max_results not clamped: %v", sum.Data["max_results"])
	}
	if sum.Data["reindexed"] != true {
		t.Fatal("first search on a fresh index should reindex")
	}
	docs := sum.Data["docs"].([]map[string]interface{})
	if len(docs) != 1 || docs[0]["title_hit"] != true {
		t.Fatalf("docs %+v", docs)
	}
	if s, _ := docs[0]["score"].(float64); s >= 0 {
		t.Fatalf("score %v", docs[0]["score"])
	}
}

func TestMemorySearchRejectsSinceUntil(t *testing.T) {
	root := t.TempDir()
	seedMD(t, root, "knowledge/a.md", "# Kestrel\n\nkestrel nests")
	r := memRegistry(t, root)
	for _, args := range []string{
		`{"query":"kestrel","since":"2026-01-01"}`,
		`{"query":"kestrel","until":"2026-11-01T00:00:00.5Z"}`,
		`{"query":"kestrel","since":"2020-01-01","until":"2026-01-01"}`,
	} {
		out, sum, err := r.memorySearch(args)
		if err == nil || out != "" {
			t.Fatalf("%s: want an error and no results, got %q err=%v", args, out, err)
		}
		if !strings.Contains(err.Error(), "since/until are not supported") || !strings.Contains(err.Error(), "daily/YYYY-MM-DD.md") {
			t.Fatalf("error %v", err)
		}
		if sum == nil || sum.Hits != 0 || !sum.Empty || sum.Data["hit_count"] != 0 {
			t.Fatalf("summary %+v", sum)
		}
		if sum.Data["docs"] == nil {
			t.Fatal("rejected call returned no summary")
		}
	}
	if sum := mustSummary(t, r, `{"query":"kestrel","since":"2026-01-01","until":"2026-02-01"}`); sum.Data["since"] != "2026-01-01" || sum.Data["until"] != "2026-02-01" {
		t.Fatalf("rejected values not recorded: %+v", sum.Data)
	}
	// Blank values are absent, not a rejection.
	out, sum := runSearch(t, r, map[string]any{"query": "kestrel", "since": "  ", "until": ""})
	if !strings.Contains(out, "knowledge/a.md") || sum.Data["since"] != "  " {
		t.Fatalf("blank since should still search: %q %+v", out, sum.Data["since"])
	}
}

func mustSummary(t *testing.T, r *Registry, args string) *ResultSummary {
	t.Helper()
	_, sum, err := r.memorySearch(args)
	if err == nil || sum == nil {
		t.Fatalf("expected error with summary, err=%v", err)
	}
	return sum
}

func TestMemorySearchJunkFloorDropsWeakKeepsTitleHit(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 24; i++ {
		seedMD(t, root, fmt.Sprintf("session/w%02d.md", i), "# Notes\n\ncommonterm commonterm commonterm filler text about the day.\n")
	}
	seedMD(t, root, "knowledge/rare.md", "# Other\n\nrareterm commonterm is the answer the search wanted.\n")
	seedMD(t, root, "knowledge/title-weak.md", "# Commonterm\n\nunrelated filler about birds and trees and weather.\n")
	r := memRegistry(t, root)
	out, sum := runSearch(t, r, map[string]any{"query": "rareterm commonterm", "max_results": 15})
	paths := hitPaths(out)
	if !strings.Contains(strings.Join(paths, ","), "knowledge/rare.md") {
		t.Fatalf("leader missing: %v\n%s", paths, out)
	}
	if !strings.Contains(strings.Join(paths, ","), "knowledge/title-weak.md") {
		t.Fatalf("title hit dropped: %v\nleader=%v dropped=%v\n%s", paths, sum.Data["leader_score"], sum.Data["dropped_weak"], out)
	}
	for _, p := range paths {
		if strings.HasPrefix(p, "session/w") {
			t.Fatalf("weak body hit kept: %v\nleader=%v", paths, sum.Data["leader_score"])
		}
	}
	if asInt(sum.Data["dropped_weak"]) < 1 {
		t.Fatalf("dropped_weak %v", sum.Data["dropped_weak"])
	}
	leader, ok := sum.Data["leader_score"].(float64)
	if !ok {
		t.Fatalf("leader_score %T %v", sum.Data["leader_score"], sum.Data["leader_score"])
	}
	// The kept title hit has to be one the floor would have dropped on score
	// alone, otherwise this passes without exercising title_hit.
	var titleScore float64
	var foundScore bool
	for _, doc := range sum.Data["docs"].([]map[string]interface{}) {
		if doc["path"] == "knowledge/title-weak.md" {
			titleScore, _ = doc["score"].(float64)
			foundScore = true
		}
	}
	if !foundScore {
		t.Fatal("title doc missing from summary")
	}
	if titleScore <= leader*junkFactor {
		t.Fatalf("title hit score %v is inside the floor (leader %v); fixture does not prove title_hit is kept", titleScore, leader)
	}
}

func TestMemorySearchGateAdvisoryDoesNotCap(t *testing.T) {
	t.Setenv("MARBLE_MEMSEARCH_GATE", "advisory")
	root := t.TempDir()
	for i := 0; i < 12; i++ {
		seedMD(t, root, fmt.Sprintf("knowledge/n%02d.md", i), "# Notes\n\nalpha beta appears in every note here.\n")
	}
	r := memRegistry(t, root)
	out, sum := runSearch(t, r, map[string]any{"query": "alpha beta", "max_results": 10})
	if !strings.HasPrefix(out, "low discrimination: no term is distinctive (") || !strings.Contains(out, "add a specific name.") {
		t.Fatalf("note missing: %q", out)
	}
	paths := searchPaths(out)
	if len(paths) <= gateCapBase {
		t.Fatalf("advisory capped at %d: %v", len(paths), paths)
	}
	if sum.Data["would_gate"] != true || sum.Data["gate_mode"] != "advisory" || sum.Data["gate_reason"] == "" {
		t.Fatalf("gate telemetry %+v", sum.Data)
	}
	if sum.Hits != len(paths) {
		t.Fatalf("summary hits %d paths %d", sum.Hits, len(paths))
	}
}

func TestMemorySearchGateCapKeepsTitleHit(t *testing.T) {
	t.Setenv("MARBLE_MEMSEARCH_GATE", "cap")
	root := t.TempDir()
	for i := 0; i < 15; i++ {
		seedMD(t, root, fmt.Sprintf("session/a%02d.md", i), "# Notes\n\nalpha beta alpha beta alpha beta in the body only.\n")
	}
	// A long title still contains the query, so title_hit is set, but length
	// normalisation pushes it to the bottom of an otherwise flat list. A cap
	// of 3 without the title-hit union would drop it.
	filler := strings.Repeat("fillerword ", 400)
	seedMD(t, root, "session/zzz-title.md", "# Alpha beta "+filler+"\n\nunrelated prose about weather.\n")
	r := memRegistry(t, root)
	out, sum := runSearch(t, r, map[string]any{"query": "alpha beta", "max_results": 10})
	paths := searchPaths(out)
	if sum.Data["would_gate"] != true || sum.Data["gate_mode"] != "cap" {
		t.Fatalf("gate %+v", sum.Data)
	}
	if len(paths) > gateCapMax {
		t.Fatalf("cap let %d through: %v", len(paths), paths)
	}
	if len(paths) < 1 {
		t.Fatalf("cap returned nothing: %q", out)
	}
	foundTitle := false
	for _, p := range paths {
		if p == "session/zzz-title.md" {
			foundTitle = true
		}
	}
	if !foundTitle {
		t.Fatalf("title hit missing from capped results: %v\n%s", paths, out)
	}
	// The non-title page stays at 3; the title hit is the union on top.
	nonTitle := 0
	for _, p := range paths {
		if p != "session/zzz-title.md" {
			nonTitle++
		}
	}
	if nonTitle > gateCapBase {
		t.Fatalf("non-title hits %d: %v", nonTitle, paths)
	}
	uncapped, err := r.MemIndex.Search(memsearch.BuildQuery("alpha beta"), memsearch.Options{Max: 25})
	if err != nil {
		t.Fatal(err)
	}
	rank := -1
	for i, h := range uncapped.Hits {
		if h.Path == "session/zzz-title.md" {
			rank = i
			if !h.TitleHit {
				t.Fatal("fixture title doc is not a title hit")
			}
		}
	}
	if rank < gateCapBase {
		t.Fatalf("fixture no longer ranks the title hit below the cap (rank %d); the union is untested", rank)
	}
}

func TestMemorySearchNoScoreBandWhenNotDistinctive(t *testing.T) {
	t.Setenv("MARBLE_MEMSEARCH_GATE", "off")
	root := t.TempDir()
	for i := 0; i < 12; i++ {
		seedMD(t, root, fmt.Sprintf("knowledge/n%02d.md", i), "# Notes\n\nalpha beta appears in every note here.\n")
	}
	seedMD(t, root, "knowledge/rare.md", "# Kestrel\n\nkestrel nests on the cliff and nowhere else.\n")
	r := memRegistry(t, root)
	out, sum := runSearch(t, r, map[string]any{"query": "alpha beta"})
	for _, band := range []string{"[strong]", "[partial]", "[weak]"} {
		if strings.Contains(out, band) {
			t.Fatalf("band %s printed on a flat query: %q", band, out)
		}
	}
	if sum.Data["would_gate"] != true {
		t.Fatalf("would_gate %+v", sum.Data["would_gate"])
	}
	// off is telemetry only: no note, no cap.
	if strings.Contains(out, "low discrimination") {
		t.Fatalf("off mode printed a note: %q", out)
	}
	// A distinctive query still carries a band. Bands are how a good query
	// is allowed to look confident.
	out, sum = runSearch(t, r, map[string]any{"query": "kestrel"})
	if strings.Contains(out, "[strong]") || strings.Contains(out, "[partial]") || strings.Contains(out, "[weak]") {
		docs := sum.Data["docs"].([]map[string]interface{})
		if len(docs) != 1 || docs[0]["score_norm"] == nil {
			t.Fatalf("band without score_norm: %+v", docs)
		}
	} else {
		t.Fatalf("distinctive query printed no band: %q", out)
	}
	if sum.Data["would_gate"] != false {
		t.Fatalf("kestrel should be distinctive: %+v", sum.Data["would_gate"])
	}
	// Spread is logged and never printed.
	if _, ok := sum.Data["score_spread"]; !ok {
		t.Fatal("no score_spread")
	}
	if _, ok := sum.Data["plateau"]; !ok {
		t.Fatal("no plateau")
	}
	if strings.Contains(out, "plateau") || strings.Contains(out, "score_spread") {
		t.Fatalf("spread leaked into text: %q", out)
	}
}

func searchPaths(out string) []string {
	if out == "no matches" {
		return nil
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "low discrimination:") || strings.HasPrefix(line, "negation present") || strings.HasPrefix(line, "[degraded:") {
			continue
		}
		p, _, ok := strings.Cut(line, ": ")
		if !ok || !strings.Contains(p, "/") {
			continue
		}
		paths = append(paths, p)
	}
	return paths
}

func TestMemoryFetchHeadingSection(t *testing.T) {
	root := t.TempDir()
	body := "# Top\n\nintro paragraph\n\n## Setup\n\nDo the setup steps here.\n\n### Detail\n\nNested detail stays.\n\n## Other\n\nNot this section.\n"
	seedMD(t, root, "knowledge/note.md", body)
	r := memRegistry(t, root)
	out, err := r.memoryFetch(`{"path":"knowledge/note.md","heading":"setup"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "## Setup") || !strings.Contains(out, "Do the setup steps here.") || !strings.Contains(out, "Nested detail stays.") {
		t.Fatalf("section missing its body: %q", out)
	}
	if strings.Contains(out, "Not this section") || strings.Contains(out, "intro paragraph") {
		t.Fatalf("section spilled: %q", out)
	}
	out, err = r.memoryFetch(`{"path":"knowledge/note.md","heading":"no-such-heading"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, `no heading matching "no-such-heading"; returning the whole file`) || !strings.Contains(out, "Not this section") || !strings.Contains(out, "intro paragraph") {
		t.Fatalf("missing-heading fallback: %q", out)
	}
	out, err = r.memoryFetch(`{"path":"knowledge/note.md"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != body {
		t.Fatalf("whole file changed: %q", out)
	}
}

func TestQueryFingerprintIgnoresTimeAndOrder(t *testing.T) {
	a := queryFingerprint(memsearch.BuildQuery("MCP Server internet").Terms, "all", []string{"Ops", "net"})
	b := queryFingerprint(memsearch.BuildQuery("internet server mcp").Terms, "ALL", []string{"net", "ops"})
	if a != b {
		t.Fatalf("order and case changed the fingerprint: %s vs %s", a, b)
	}
	if len(a) != 12 {
		t.Fatalf("fingerprint %q", a)
	}
	if queryFingerprint(memsearch.BuildQuery("mcp server internet").Terms, "session", []string{"ops", "net"}) == a {
		t.Fatal("scope was ignored")
	}
	if queryFingerprint(memsearch.BuildQuery("mcp server internet").Terms, "", []string{"other"}) == a {
		t.Fatal("tags were ignored")
	}
	// "" and "all" are the same search. since, until, and max_results are not.
	fp1 := ToolFingerprint("memory_search", `{"query":"mcp server internet","since":"2026-01-01","until":"2026-02-01","max_results":10}`)
	fp2 := ToolFingerprint("memory_search", `{"query":"internet MCP server","until":"2026-11-01T00:00:00.0001Z","max_results":3,"scope":"all"}`)
	if fp1 != fp2 {
		t.Fatalf("fingerprint not stable:\n%s\n%s", fp1, fp2)
	}
	if ToolFingerprint("memory_search", `{"query":"mcp server internet","scope":"daily"}`) == fp1 {
		t.Fatal("daily scope matched all")
	}

	r := &Registry{}
	tc := &TurnContext{}
	out := "knowledge/a.md: the same page"
	args := []string{
		`{"query":"mcp server internet","until":"2026-11-01T00:00:00.5Z"}`,
		`{"query":"internet server mcp","until":"2026-11-01T00:00:00.25Z","max_results":25}`,
		`{"query":"MCP internet server","since":"2020-01-01"}`,
	}
	for i, argsJSON := range args {
		got := r.noteRepeat("memory_search", argsJSON, out, tc)
		if i < 2 && strings.Contains(got, "identical call") {
			t.Fatalf("call %d noted too early: %q", i+1, got)
		}
		if i == 2 && !strings.Contains(got, "identical call #3") {
			t.Fatalf("third call: %q", got)
		}
	}
	// A different scope is a different query, even with the same words.
	if got := r.noteRepeat("memory_search", `{"query":"mcp server internet","scope":"knowledge"}`, out, tc); strings.Contains(got, "identical call") {
		t.Fatalf("different scope treated as a repeat: %q", got)
	}
}

func TestMemorySearchNegationNote(t *testing.T) {
	t.Setenv("MARBLE_MEMSEARCH_GATE", "advisory")
	root := t.TempDir()
	seedMD(t, root, "knowledge/a.md", "# Signing\n\nThe package was not signed.\n")
	r := memRegistry(t, root)
	out, sum := runSearch(t, r, map[string]any{"query": "not signed"})
	if !sum.Data["negations_present"].(bool) {
		t.Fatalf("negations_present %+v", sum.Data["negations_present"])
	}
	if !strings.Contains(out, `negation present ("not") but the index cannot express NOT — verify the results.`) {
		t.Fatalf("note missing: %q", out)
	}
	dropped, _ := sum.Data["stopwords_dropped"].([]string)
	for _, d := range dropped {
		if d == "not" {
			t.Fatalf("not was dropped: %v", dropped)
		}
	}
	t.Setenv("MARBLE_MEMSEARCH_GATE", "off")
	out, sum = runSearch(t, r, map[string]any{"query": "not signed"})
	if !sum.Data["negations_present"].(bool) || strings.Contains(out, "negation present") {
		t.Fatalf("off mode should keep the flag and hide the note: %q %+v", out, sum.Data["negations_present"])
	}
}

func TestMemoryWriteIsSearchableImmediately(t *testing.T) {
	root := t.TempDir()
	r := memRegistry(t, root)
	if out, _ := runSearch(t, r, map[string]any{"query": "kestrel"}); out != "no matches" {
		t.Fatalf("before write: %q", out)
	}
	if _, err := r.memoryWrite(`{"topic":"Kestrel facts","content":"kestrels hover"}`); err != nil {
		t.Fatal(err)
	}
	out, _ := runSearch(t, r, map[string]any{"query": "kestrel"})
	if p := hitPaths(out); len(p) != 1 || p[0] != "knowledge/kestrel-facts.md" {
		t.Fatalf("after write: %q", out)
	}
}
