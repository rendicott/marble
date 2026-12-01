# ADR-0042: memory_search Query Discrimination — Reject What Is Ignored, Relax Before Widening, Say When a Query Carries No Signal

| Field | Value |
|-------|-------|
| **Status** | **Proposed** (2026-11-29) — needs the operator's decision on §5 and the open questions |
| **Date** | 2026-11-29 |
| **Author** | — |
| **Deciders** | Project owner |
| **Tags** | tools, memory, search, fts5, bm25, telemetry, thrash, no-schema-change |
| **Extends** | ADR-0002 (session memory), ADR-0005 (tools & agent loop), ADR-0022 (long-turn efficiency / thrash rails), ADR-0031 (subprocess context — `MemoryHits`) |
| **Design note** | `adr-0042-brief.md` (operator workspace) — the measurements, the research survey, and the seven-step plan this ADR reviews. This ADR accepts some steps, changes others, and rejects one; §10 lists every difference. |
| **Evidence** | Two sessions on rini, 2026-11-28, from `tool_call_log` (schema v16). **A** (pre-FTS5): 33 `memory_search` calls in 32 s, 100 % saturated, 0 answering documents. **B** (post-FTS5, v0.4.38): **101** calls, **86 of them one query** bisecting a `since`/`until` window down to 2⁻¹⁸ s, 165,777 result chars (≈ 41k tokens), 10 hits every call, answer found only after the agent abandoned the tool. Term statistics from rini's live 545-document index. |
| **Code references** | `file:line` citations verified against `ff1551c`, 2026-11-29. Line numbers will drift; the named symbols are the durable reference. FTS5 behaviour is cited from the SQLite 3.41.2 amalgamation compiled into `modernc.org/sqlite v1.28.0` (`fts5Bm25GetData`, `fts5Bm25Function`). |

## Context

### Incident A — the walk that never reached the answer (fixed in v0.4.38)

Session `0whdf247x5`, 2026-11-28T09:39:31–09:40:03Z, linear search.

| Metric | Value |
|--------|-------|
| `memory_search` calls | 33 in 32 s |
| Calls returning exactly `max_results` | 33 / 33 (100 % saturated) |
| Result chars into the prompt | 47,124 (≈ 11.8k tokens) |
| Distinct docs returned | 77 |
| Docs that answered the question | **0** |
| Deepest file the walk opened | #26 of 223 (11 % of the store) |

The three answering documents (`session/0wgd6wmss3.md`, `0wggw9ty7a.md`, `0wghsjyc0c.md`, all
mentioning "Azure Trusted Signing") sort at 183, 193 and 196 of 223. The old walk
(`memorySearchLinear`, `internal/tools/memory_skills.go:215`) ran `session` first, matched any
single `strings.Fields` token by `strings.Contains`, and returned `fmt.Errorf("done")` at
`len(hits) >= limit` (`:227-228`). "windows" filled the quota in about twenty files.

v0.4.38 replaced it with FTS5 + BM25 (`internal/memsearch`). On the same 545-document index the
incident-A query now ranks the answers **1, 3 and 10 of 437**. That ranking is correct. The
denominator is the next problem: **437 of 545 documents (80 %) match the query at all**, because
`BuildQuery` joins every content term with `OR` (`internal/memsearch/query.go:74`).

### Incident B — ranking worked; the query and one parameter did not

Session `0whdrpypxd`, 2026-11-28T19:16:57–19:19:43Z, model `deepseek-flash`, 115 messages,
**after** FTS5 shipped.

| Metric | Value |
|--------|-------|
| `memory_search` calls | **101** |
| Distinct queries | 16 |
| Calls with query `"mcp server internet"` | **86** |
| Result chars into the prompt | **165,777** (≈ 41.4k tokens) |
| Hits | exactly 10 on every call — never empty |
| Latency | median 57 ms |
| Top scores | −6.0988, −6.0938, −6.0737, −6.0186, −5.9801, −5.9053 — every `title_hit=false` |

The 86 calls bisected a time window:

```text
until 2026-11-01T00:00:00.5
until 2026-11-01T00:00:00.25
   … 50 halvings …
until 2026-11-01T00:00:00.000003814697265625
```

`since` and `until` are declared in the tool schema (`internal/tools/specs.go:501-502`; the
description at `:496` even advertises "by keywords, **time**, tags"), parsed into
`memSearchArgs` (`memory_skills.go:17-18`), written into the telemetry summary (`:103-104`), and
**never applied**. `memsearch.Options` (`internal/memsearch/search.go`, `type Options`) has no
time field. Every call returned the same ten documents, which the model read as "still too
broad" and narrowed again. At 19:19:35 it stopped searching, called `memory_fetch` on
`0wdqmp24r1`, `grep`ped the spill file twice, and found its answer.

### Why the telemetry did not catch it

`/api/tool-log/stats?tool=memory_search` reported `distinct_query_rate 0.978` and
`consecutive_same_args 0`. Both are computed correctly (`ToolCallLogStats`,
`internal/db/tool_log.go:167`): 85 of 86 `args_json` strings differed by numeric jitter in
`until`, and no two adjacent calls were byte-identical. Both metrics measure **argument
identity**; this loop varied its arguments by a microsecond.

The same blindness reaches the model. The always-on repeat-awareness advisory
(`tc.RepeatSummary(3, 4)`, `internal/session/loop.go:436`) and the per-call repeat note
(`noteRepeat`, `internal/tools/repeat.go:43`) key on `ToolFingerprint` (`thrash.go:94`), which
normalises arguments only for a few named tools (`normalizeArgsForFingerprint`, `:105`).
`memory_search` is not one of them, so 86 calls with identical results produced 86 distinct
fingerprints and **no advisory**. The harness already had the right mechanism; it was keyed on
the wrong identity.

### Term statistics (rini, N = 545)

Measured by the brief (df counted from `mem_doc`). The last column is **derived here** from the
same df using the IDF formula FTS5 actually scores with (next section).

| Term | df | Share | IDF, Lucene `ln(1+(N−n+½)/(n+½))` | IDF, FTS5 `ln((N−n+½)/(n+½))`, clamped |
|------|----|-------|----------------------------------|-------------------------------------|
| `mcp` | 290 | **53.2 %** | 0.63 | **1e-6** (clamped) |
| `server` | 269 | **49.4 %** | 0.71 | 0.026 |
| `windows` | 200 | 36.7 % | 1.00 | 0.544 |
| `signing` | 153 | 28.1 % | 1.27 | 0.939 |
| `internet` | 102 | 18.7 % | 1.67 | 1.465 |
| `trusted` | 69 | 12.7 % | 2.06 | 1.925 |
| `smartscreen` | 19 | 3.5 % | 3.33 | 3.296 |
| `azure` | 14 | 2.6 % | 3.63 | 3.601 |
| `signtool` | 3 | 0.6 % | 5.05 | 5.043 |

| Query | Max IDF (Lucene) | Mean IDF (Lucene) | Outcome |
|-------|------------------|-------------------|---------|
| `mcp server internet` | **1.673** | **1.003** | 86 calls, flat −6.1 plateau, no answer |
| `windows signing certificate smartscreen ev` | 3.332 | 1.868 | answer at rank 1 of 437 |
| `azure trusted signing` | 3.628 | 2.320 | the three answers at 1–3 |

On these three queries, max IDF separates good from bad, and it can be computed before any
document is scored. Three queries are not a calibration set (see Open question 1).

### What the engine does with those terms (derived from source, not measured)

Reading `fts5Bm25GetData` / `fts5Bm25Function` in the SQLite 3.41.2 build Marble links:

1. **IDF is `ln((N − n + 0.5)/(n + 0.5))`, and any value ≤ 0 is replaced by `1e-6`.** That
   is the non-`+1` variant. Every term in half the corpus or more scores 0. In Incident B,
   `mcp` contributed **nothing** to ranking and `server` contributed about 2 %. The brief's
   Lucene-IDF column describes a predictor, not what the engine computes.
2. **Each phrase in the MATCH expression is scored separately, and its term frequency
   saturates at `k1 + 1 = 2.2`** (column weights scale tf before saturation, not after). So
   a document's score cannot exceed `2.2 × Σ IDF(phrase)`.
3. **The last term is two phrases.** `BuildQuery` emits `"t1" OR … OR "tn" OR "tn"*`
   (`query.go:73-74`), so the last term is counted twice and its IDF is in effect doubled.
   **Term order changes ranking**: `mcp server internet` weights `internet` twice, and
   `internet server mcp` would weight `mcp` twice, which is worth 0.

For `mcp server internet` the ceiling is therefore about
`2.2 × (0 + 0.026 + 1.465 + 1.465) ≈ 6.50` (assuming the `internet*` prefix df is close to the
exact df). The observed plateau at −6.10 to −5.91 is **91–94 % of that ceiling**. The top
results were documents that say "internet" often. That is BM25 working as designed on a query
whose only effective term is in 19 % of the corpus.

### Three causes, not one

| # | Cause | What it did in B | Deterministic fix? |
|---|-------|------------------|--------------------|
| C1 | `since`/`until` accepted and ignored | Turned one bad query into **86 calls**: identical output was read as "narrow further" | **Yes**: reject them. No threshold involved. |
| C2 | Queries with no distinctive term | The other 15 queries; a plateau that looked like an answer list | **No**: needs a calibrated threshold |
| C3 | `OR` semantics and the IDF clamp | Always 10 hits (437 of 545 match in A), a near-zero junk tail, and no way to return a few hits or none | **Yes**: a relaxation ladder |

The brief treats C2 as the primary defect and C1 as a fold-in. By call count it is the other
way round. C1 caused 86 of the 101 calls, and C3 is the structural reason the tool can never
say "few" or "none". This ADR orders the work accordingly (§10, Rollout).

## Decision

**Fix the two mechanical defects first (C1, C3), because they need no tuning. Then add a
discrimination check (C2) whose engine computes facts and whose tool decides what to do with
them. Ship it advisory-only and in shadow mode until it has been calibrated against recorded
calls.**

### 1. `since` / `until`: reject them, remove them from the schema, implement later

- Remove `since` and `until` from the `memory_search` spec (`specs.go:501-502`) and remove
  "time" from its description (`:496`).
- In `memorySearch` (`memory_skills.go:53`), if either field is non-empty after
  `TrimSpace`, return an **error** (so `ok=0` in `tool_call_log`) rather than results:

  ```text
  memory_search does not filter by time: since/until are not supported and were never
  applied. Remove them. To narrow results, add a distinctive term (a name, id, error
  string or product) or use scope/tags.
  ```

  An error, not a note: a note above ten unchanged results is exactly what B misread.
  Models trained on the old schema will keep sending the fields for a while; the error
  teaches the change in one round.
- Keep recording the raw values in `data` (`:103-104`) so the rejection is visible in
  telemetry.

**Implementing** a time filter is a separate decision and does not belong here. `mem_doc`
already has `mtime_unix` (`internal/db/memindex.go:125`), so the SQL is trivial
(`AND d.mtime_unix BETWEEN ? AND ?`). The semantics are not. An mtime is when a file was last
written. A session's work happened at its start, a daily note's date is its file name, and a
knowledge file is rewritten whenever it is edited. A filter on the wrong clock is a third
accepted-and-misleading parameter. A follow-up ADR should choose the clock per kind.

**Cost:** one `if` and two lines of schema removal. **This alone ends Incident B's 86-call
loop at call two.**

### 2. A relaxation ladder: AND, then all-but-one, then OR

Replace the single `OR` expression with up to three rungs. `BuildQuery` produces all of them.
`Search` (`search.go:82`) runs them in order.

| Rung | Expression (terms `a b c`, last term prefixed) | Runs when | Fills |
|------|-----------------------------------------------|-----------|-------|
| `and` | `"a" AND "b" AND "c"*`, phrase hits first | always | up to `max` |
| `and_minus_one` | `("a" AND "b") OR ("a" AND "c"*) OR ("b" AND "c"*)` | `3 ≤ n ≤ 6` and `and` returned fewer than `max` | the remainder |
| `or` | `"a" OR "b" OR "c"*`, pruned per §3 | **only when the first two rungs returned nothing** | up to `max`, marked `relaxed: true` |

Rules:

- **Rungs 1–2 fill and rung 3 replaces.** AND hits and all-but-one hits are both plausibly
  relevant, so filling across them keeps a five-term query with one stray word from losing
  its best documents. OR hits are the dross, so they appear only when nothing better exists,
  and they are labelled.
- **Each term appears once**, the last as `"t"*` only (prefix matching includes the exact
  term). This removes the double-counting in Context item 3 and makes ranking independent of
  term order.
- `and_minus_one` is the FTS5 form of `minimum_should_match: "n−1"`. FTS5 has no `mm`
  operator. Enumerating n conjunctions is cheap up to six terms; above six, skip straight to
  `or`.
- **Empty is now reachable.** If no document contains any term, the result is
  `no matches`, which is the correct answer for an agent.
- `Result` gains `Rung string` and `Relaxed bool`; the tool logs both.

**On the brief's step 3 (phrase as a gate): rejected.** A phrase match contains every content
term, so the phrase set is a subset of the `and` rung. Gating on it would discard AND hits
whenever one accidental phrase match exists. Agents write keyword bags, not quotations, so
phrase matches are mostly accidental. Phrase-first stays as the **ordering inside the `and`
rung**, which is what `add(q.Phrase, true)` (`search.go:126`) and `TestSearchPhraseFirst`
already do.

**Regression risk, stated:** under OR, the incident-A query ranks the answers at 1, 3 and 10.
If those documents lack one of the five terms and other documents contain all five, the ladder
could push them down. The all-but-one rung exists to prevent that. Replaying the incident-A
query on rini's index is an acceptance criterion (Testing), not an assumption.

**Cost:** at most `2 + n` MATCH queries instead of 2, each LIMITed. Latency on the 545-document
index is unmeasured; budget it in tests (Open question 6).

### 3. Corpus-common terms leave the OR rung; zero scores leave the list (the junk tail)

This replaces the brief's step 6 ("dynamic stopwords"), with one difference: **common terms
are pruned from OR, never from AND.**

- In `and` and `and_minus_one`, a common term is a useful constraint. "mcp" in 53 % of notes
  still halves the candidate set, so it stays.
- In `or`, a term with **df ≥ N/2** cannot affect ranking (FTS5 gives it IDF 1e-6) and can
  only add recall: every document that matched only that term lands at score ≈ −0.0000. The
  OR rung drops such terms. The cut-off is the engine's own clamp boundary, not a tuned
  number. If every term is pruned, the OR rung returns nothing and §5's note explains why.
- **Floor:** a hit with `|score| < 5e-5` (it prints as `−0.0000` at four decimals) is never
  returned. It carries no ranking information.

This fixes the junk tail at the mechanism, so it belongs in this ADR rather than a separate
one. **Provenance note:** the brief attributes "9 of 10 slots at ≈ −0.0000" to Incident A,
which ran the pre-FTS5 linear walk and recorded no scores. The figure probably comes from the
post-fix replay or the 201-file fixture ("−0.0000 for poison filler"). The mechanism stands
either way (Context, item 1). The attribution should be corrected in the brief.

### 4. Term statistics come from FTS5, not a maintained `term → df` table

The brief proposes a `term → df` table maintained at reindex. **Rejected.** The FTS5 index is
already that table:

- **Per-term df:** `SELECT count(*) FROM mem_fts WHERE mem_fts MATCH ?` with `"term"` bound.
  That is one doclist read per term. The prefix form `"t"*` gives prefix df under the same
  definition FTS5 uses for IDF.
- **Alternative, if per-term counts prove slow:**
  `CREATE VIRTUAL TABLE temp.mem_vocab USING fts5vocab(main, mem_fts, row)` on the index
  connection, then `SELECT doc FROM mem_vocab WHERE term = ?`. A `temp` table needs no
  `MemIndexSchemaVersion` bump (`memindex.go:19`). The brief found fts5vocab "awkward through
  the Python sqlite build on the peer". That was a property of the measuring tool; FTS5 is
  compiled into the modernc build (`ENABLE_FTS5`), and fts5vocab ships with it. A unit test
  confirms it before anyone relies on it.
- **Conjunctive count** (QPP "query scope"): `SELECT count(*)` over the `and` expression,
  joined to `mem_doc` for `kind` when scoped. This number matters more than max IDF: it
  separates "every word is common" from "every word is common **and** so is their
  combination".

A maintained table would duplicate the inverted index, need a schema bump and a reindex pass,
and could drift from the thing it summarises. N and df are taken over the **whole** index
because that is what FTS5's IDF uses; scope only affects `DocsInScope`.

`Result` gains:

```go
type TermStat struct {
	Term string
	DF   int     // docs containing the term (prefix df for the last term)
	IDF  float64 // Lucene variant ln(1+(N-n+0.5)/(n+0.5)), the predictor; never negative
}

// in Result
Terms    []TermStat
N        int     // DocsIndexed, repeated for the reader
ANDHits  int     // docs matching every content term, in scope
Ceiling  float64 // 2.2 × Σ FTS5-IDF over the phrases actually scored
```

### 5. The discrimination check: facts in the engine, policy in the tool; advisory first

**Placement.** `internal/memsearch` computes and returns facts (§4) and never refuses.
`internal/tools/memory_skills.go` decides what to tell whom. Three reasons:

1. **Callers differ.** `memory_search` serves a model that can reformulate.
   `MemoryHits` (`memory_skills.go:25`, used by subprocess context — ADR-0031,
   `internal/session/subprocess_context.go:98`) injects hits that nobody asked for. A
   non-discriminative query there should inject **nothing**, not a note: no agent is waiting
   to refine it, and dross only costs tokens. That is a policy difference, so it lives in the
   policy layer.
2. **Thresholds are policy.** They will be tuned against telemetry (Open question 1). Engine
   tests should assert facts (df, AND count, rung), which do not move when a threshold moves.
3. **Precedent.** Degraded-mode wording is already added in the tool (`memSearchDegradedNote`,
   `memory_skills.go:62-71`), not the engine.

**The check.** A query is *non-discriminative* when **both** of these hold:

- **min df share > T**: every content term is in more than T of the corpus. T defaults to
  **13.5 %**, the df share at which Lucene IDF = 2.0 (`n ≈ (N+1)/e² − ½`). The brief says
  "> ~10 %"; IDF 2.0 is 13.5 % on this formula, or 11.9 % on FTS5's. The default is expressed
  as a share because a share is legible in the note and does not depend on the IDF variant.
- **ANDHits ≥ max_results**: the combination of terms does not narrow below a page either.

The second clause is the correction to the brief's step 1. Max IDF alone gates "common words,
rare combination" queries that are perfectly answerable, and it ignores the one number FTS5
can supply exactly. If B's `ANDHits` was below 10, the ladder would already have returned a
short list, and a short list is a signal in itself.

**What it does, phase 1 (ships with this ADR).** Facts only, no cap:

- Every `memory_search` text result starts with one fact line. It is added in `memorySearch`
  (`:53`), not `runMemorySearch`, because `memorySearchHits` splits the text on newlines
  (`:50`) and the header must not become a subprocess-context hit:

  ```text
  [terms: mcp 290/545 · server 269/545 · internet 102/545 · all terms: 37 docs · rung: and]
  ```

  (37 is illustrative; B's real `ANDHits` is not in the brief.)
- When the check fires, a second line follows:

  ```text
  [low-distinctiveness query: every term appears in more than 13% of notes, and 37 notes
  contain all of them. These results are not ranked by anything specific to your question.
  Add a distinctive term — a name, id, error string, product or file.]
  ```

- `data.would_gate = true` is logged, and the hits are returned unchanged.

**Phase 2 (after calibration):** when the check fires, return at most **3** hits instead of
`max`. **Never zero.** Zero is reserved for "no document contains these terms", which the
ladder now produces honestly. A gate that returns zero hides the answer when the check is
wrong, and nobody knows whether it was wrong in B (Open question 2).

**Cost:** n + 1 COUNT queries and about 150 chars of header. In B, one header line per call
would have cost 101 × ~150 ≈ 15k chars and saved nothing by itself. The savings come from
§1 ending the loop.

### 6. Ceiling-normalised quality: log it, do not print it

The brief's step 4 divides bm25 by `Σ IDF(t)` for a 0…1 match quality. Corrected and kept as
**telemetry only**:

- Use the bound the engine actually has: `quality = |score| / Ceiling`, where `Ceiling =
  (k1 + 1) × Σ FTS5-IDF` over the phrases in the rung that produced the hit. With k1 = 1.2
  this lies in [0, 1) for any column weights, because weights scale tf before saturation
  (Context, item 2). Dividing by Lucene IDF, as the brief's formula implies, mixes two IDFs
  and is not bounded by 1.
- **It does not detect C2.** By the arithmetic above, B's plateau sits at about 0.91–0.94.
  Quality measures how fully a document matches the query's terms, not whether the terms
  discriminate. On a common-term query, saturation makes the dross score as "confident". A
  printed `0.94` beside each B hit would have made the loop more convincing, not less. So
  `docs[].quality` and `quality_top1` go in the summary for calibration, and nothing goes in
  the text.

**On min–max normalisation (the brief's "trap"): agreed, with the reason stated precisely.**
Min–max within a result list maps the top hit to 1.0 by construction, so no threshold on it
can ever reject the top hit, and any plateau looks like a confident ranking. It throws away
the absolute level, which is the one thing a bad-query detector needs. It is legitimate for
**fusing** two ranked lists (Elastic's documented use, and the hybrid case deferred below),
and illegitimate for **judging** one. Ceiling normalisation keeps the absolute level because
its denominator comes from the query, not the result set.

### 7. Score spread: log it, never emit it alone

The brief's step 5 flags a plateau when `(top1 − top10)/|top1| < ~10 %`. Kept as a logged
feature (`spread_top`), with no text until calibrated, for two reasons:

- **It shares min–max's blind spot.** It is scale-free, so ten equally excellent hits (a
  recurring daily-note topic, several sessions on one feature) look exactly like ten equally
  irrelevant ones. On its own it would flag the good case.
- **Under the ladder, k varies.** Compute over `top1 … topk` with `k = len(hits)`, and treat
  `k < 3` as undefined.

It can join the check in §5 as a third clause if calibration shows it adds separation. B's
top-6 spread is (6.0988 − 5.9053)/6.0988 = **3.2 %**. The brief does not give its top-10.

### 8. A semantic fingerprint for memory_search; leave `--anti-repeat-n` alone

Add `case "memory_search":` to `normalizeArgsForFingerprint` (`thrash.go:105`), with the
fingerprint `search|` + sorted `Terms` + scope + sorted lowercased tags + clamped
`max_results`. `since`/`until` are not part of it (§1 rejects them anyway, but a stale model
must not dodge the fingerprint while that error is in flight).

That is enough to bring the **existing, always-on** repeat note (`repeat.go:18`, three
identical results) and the advisory (`loop.go:436`) to bear on a B-shaped loop by call three.

**On the brief's "turn `--anti-repeat-n` back on (it is 0 on rini)": rejected as worded.** It
is 0 on every harness. ADR-0022 made identical-fingerprint hard-fail opt-in on purpose
(`internal/config/config.go:142-145`), because legitimate polling shares fingerprints. The
advisory channel is the right strength here, and the advisory was what failed, through the
fingerprint. Flipping a global default to fix one tool's fingerprint would reopen ADR-0022.

### 9. Telemetry the next incident needs

In the `memory_search` summary `data` (all additive, no schema change; `result_summary_json` is
free JSON):

| Field | Meaning |
|-------|---------|
| `rung`, `relaxed` | §2 |
| `term_df` | `{term: df}`, plus `docs_total_n` |
| `min_df_share`, `max_idf`, `mean_idf` | §5 predictor inputs (Lucene IDF, comparable with the brief) |
| `and_hits` | §4 conjunctive count |
| `quality_top1`, `docs[].quality`, `spread_top` | §6, §7 |
| `would_gate` | §5 check result, logged in both phases |
| `fingerprint` | §8, so the stats endpoint can use it without re-deriving |
| `rejected_args` | §1, e.g. `["since","until"]` |

In `ToolCallLogStats` (`tool_log.go:167`), two new fields beside the existing ones:

- `distinct_fingerprint_rate`: distinct `(session, data.fingerprint)` over calls. B would have
  scored about 16/101 ≈ 0.16 where `distinct_query_rate` reported 0.978.
- `saturated_rate`: the fraction of calls with `hit_count == data.max_results`. A read 1.0 and
  B read 1.0; neither number was being looked at.

`distinct_query_rate` stays. It is honest about what it measures, and the docs comment
(`tool_log.go:163-165`) should say that it measures argument identity.

### 10. Where this ADR differs from the brief

| Brief step | This ADR | Why |
|------------|----------|-----|
| 1. Pre-retrieval maxIDF gate as primary fix, refusing with a message | **Kept, demoted, changed.** Advisory note in phase 1, cap at 3 (never zero) in phase 2. Fires on min-df-share **and** conjunctive count, not max IDF alone. In the tool, not the engine. | C1 caused 86 of 101 calls and has a threshold-free fix. Max IDF ignores the combination. The threshold is one measurement. |
| — maintained `term → df` table | **Rejected**: FTS5 doclist counts or a `temp` fts5vocab | Duplicates the index, needs a schema bump, can drift |
| 2. AND, then OR on zero | **Kept and extended**: AND → all-but-one → OR; rungs 1–2 fill, OR only on empty; each term once | Prevents a single stray term collapsing a long query straight into OR dross |
| 3. Phrase as a gate | **Rejected**: phrase-first ordering inside the AND rung (status quo) | Phrase ⊂ AND; agent queries are keyword bags |
| 4. Printable 0…1 score | **Kept as telemetry, not printed**; denominator corrected to `2.2 × Σ FTS5-IDF` | Reads ≈ 0.93 on B's dross: it measures match completeness, not discrimination |
| 5. Spread check with text warning | **Logged only**; candidate third clause for §5 | Scale-free, so it flags many-good-answer queries too |
| 6. Dynamic stopwords | **Narrowed**: prune df ≥ N/2 terms from the **OR rung only**; keep them in AND | Common terms are good AND constraints; in OR they only add the junk tail |
| 7. Semantic fingerprint + `--anti-repeat-n` on | **Fingerprint kept; flag left off** | The always-on advisory is sufficient once the fingerprint is right; ADR-0022 made hard-fail opt-in deliberately |
| Fold-in: since/until | **Promoted to §1, ships first; rejected now, implemented in a later ADR** | Proximate cause of the loop; choosing a time filter's clock is its own decision |
| Fold-in: junk tail | **In this ADR (§3)**, plus one new defect: last-term double counting | Same mechanism as the gate (the IDF clamp), same df facts |

## Consequences

**Bounded claim.** None of this finds an answer that is not in the corpus, and none of it makes
a vague question specific. The best outcome is that the tool fails fast, says why in numbers
the model can act on, and stops supplying identical output for a loop to feed on.

| Scenario | Outcome |
|----------|---------|
| Agent passes `since`/`until` (B's 86 calls) | Error on call one, naming the reason. **Solved.** |
| Agent repeats a semantically identical search | Repeat note on call three and a standing advisory, through the existing channel. **Solved for the visible case.** |
| All-common-term query (B's other 15 calls) | Fact line and low-distinctiveness note; still 10 hits in phase 1, 3 in phase 2. **Mitigated**: the threshold is unproven. |
| Multi-term query whose terms co-occur in few docs | AND rung returns a short list; `saturated_rate` falls. **Improved.** |
| Five-term query with one stray word (A) | All-but-one rung keeps the relevant set. **Expected; must be verified by replay.** |
| Query matching only corpus-common terms under OR | No −0.0000 tail. **Solved.** |
| Answer present, but described in words the query does not use | Still missed. Vocabulary mismatch is out of scope (embeddings, deferred). **Not solved.** |
| Answer not in memory | `no matches` or a labelled weak list, sooner. **Correctly not solved.** |

- **Result counts drop and become variable.** Prompts and tests that assume `hit_count ==
  max_results` change. Fewer tokens is the intent.
- **Scores change for every query** (single phrase per term, ladder). Any tooling comparing
  raw bm25 across versions breaks. Raw bm25 was never comparable across queries anyway.
- **Per-call cost rises** by `n + 1` COUNTs and up to two extra MATCH rungs. Unmeasured; see
  Open question 6.
- **A false-positive note can mislead.** A useful query flagged "low distinctiveness" may be
  abandoned early. Phase 1 keeps the hits, so the cost is a wasted reformulation, not a
  hidden answer.
- **Models lose a parameter** they believed in. That is the point: a parameter that does
  nothing is worse than an absent one.

## Alternatives rejected

| Alternative | Why not |
|-------------|---------|
| Lucene `coord` (matched/total clause boost) as such | Retired in Lucene 7 (LUCENE-7369) and absent from FTS5. Its intent, rewarding documents that match more terms, is met structurally by the ladder, which filters rather than boosts. |
| Min–max normalisation + `min_score` | Forces the best hit to 1.0; a plateau of dross normalises into confidence (§6). Right for fusion, wrong for judgement. |
| Embeddings / hybrid retrieval now | Bridges vocabulary mismatch, not underspecified intent. B's query would match confidently and plateau with different numbers. Also a new dependency (cf. ADR-0037 Locked 4). Deferred, not ruled out. |
| Static corpus stopword list (add "mcp", "server"…) | Corpus-specific: "mcp" is common on rini and rare elsewhere. Rots as memory grows, and removing a term from AND discards a good constraint. |
| A maintained `term → df` table | Duplicates FTS5's own index; schema bump; drift risk (§4). |
| Phrase-only gate | Phrase ⊂ AND; hides AND hits for incidental phrases (§2). |
| Hard refusal (zero hits) on a low max IDF | Uncalibrated threshold with an unrecoverable failure mode: it hides the answer when wrong (§5, Open question 2). |
| Silently ignoring `since`/`until` but noting it in the text | B shows a note beside unchanged results is read as "narrow further". An error changes the next call. |
| Global `--anti-repeat-n=3` | Reopens ADR-0022's opt-in decision to fix one tool's fingerprint (§8). |
| Gate in `internal/memsearch` | Engine callers need different policies (`MemoryHits` vs the model-facing tool); thresholds would leak into engine tests (§5). |

## Open questions

1. **Is the threshold right?** T = 13.5 % (Lucene max IDF 2.0) comes from one bad query and two
   good ones, and `trusted` (df 69) clears it by five documents. It is a placeholder, not a
   finding. **Calibration plan, against `tool_call_log`** (the brief counts 134
   `memory_search` rows on rini; not verified here):
   1. Export `session_id, seq, ts, args_json, result_summary_json, hit_count` for
      `tool_name='memory_search'`, plus every other tool row in the same sessions (needed to
      label outcomes).
   2. **Deduplicate by (session, §8 fingerprint)** before anything else. B is 101 of the
      rows; undeduplicated, one session decides the threshold. Report the deduplicated count.
      It may be too small to fit anything.
   3. Label each query chain by what followed. **Success:** a returned path is
      `memory_fetch`ed and no overlapping-term search follows within the next 5 calls.
      **Failure:** 3 or more reformulations with overlapping terms, or abandonment (a fetch or
      shell read of a path never returned). Hand-review every label; the set is small enough.
   4. Recompute features against the current index: min df share, max/mean IDF, `and_hits`,
      and, for post-FTS5 rows only, `quality_top1` and `spread_top` from the logged
      `docs[].score`. Caveat: df has drifted since the calls were made, and pre-FTS5 rows
      (A) have no scores.
   5. Choose the **largest T that flags no success-labelled query**, because a false positive
      costs more than a miss, and report its margin. If no T separates the classes, phase 2
      does not ship; the fact line stays.
   6. Repeat on the phase-1 shadow log (`would_gate`) after several weeks of normal use, which
      is a better sample than two incidents.
2. **Should a gated query return zero hits or a few?** This ADR says never zero (phase 2: 3).
   ~~The deciding fact is in the existing log: was `0wdqmp24r1` among B's returned
   `data.docs`?~~ **RESOLVED — the "never zero" decision is now supported by evidence.**
   `session/0wdqmp24r1.md` **was** returned, in **2 of B's 101** result sets, and the agent
   still abandoned search and `memory_fetch`ed it by hand (`{"session_id": "0wdqmp24r1"}`).
   So the answer was on screen and the failure was **presentation**, not retrieval: the
   excerpt did not show the model it was the answer. A gate returning zero would have hidden
   a document that was actually delivered. Phase 2's cap-at-3 stands; zero stays reserved for
   "no document contains these terms." The corollary is a new problem this ADR does not
   solve: **when the answer is present but unrecognisable, the excerpt is the defect.**
   Measured 2026-11-29 by the harness agent against session `0whdrpypxd`'s recorded rows.
3. **Engine or tool?** This ADR says the tool (§5). The counter-argument is that a future HTTP
   search endpoint would have to re-implement the policy. If one appears, move the policy into
   a small `memsearch/policy.go` that is still separate from `Search`, rather than into
   `Search`.
4. **B's conjunctive count.** ~~How many of the 545 documents contain all of `mcp`, `server`
   and `internet`? If it is below 10, the ladder alone would have produced a visibly short
   list in B, and the case for the §5 check weakens.~~ **RESOLVED — and it strengthens §5.**
   Measured on rini's live index (N = 545), 2026-11-29:

   | rung for `mcp server internet` | documents |
   |---|---|
   | AND of all three | **82** (15.0 %) |
   | all-but-`mcp` (`server` + `internet`) | 88 |
   | all-but-`server` (`mcp` + `internet`) | 92 |
   | all-but-`internet` (`mcp` + `server`) | 190 |

   Every rung is far above a page of 10, so **the ladder alone would not have shortened B's
   list at all** — it would still have returned a full, uniformly weak page, just via a
   narrower rung. The §5 discrimination check is therefore load-bearing, not decorative. The
   same measurement on incident A's query gives `AND(windows, signing, smartscreen)` = 15 and
   `AND(azure, trusted, signing)` = 11: both just above a page, so A would have produced a
   short-but-not-empty list under the ladder, which is the intended signal.
5. **Does the incident-A replay hold under the ladder?** The three answer documents must stay
   in the top 10 for `windows signing certificate smartscreen ev`. If they lack a term, the
   all-but-one rung must catch them; if they lack two, this ADR's ladder regresses A, and the
   rung design needs revisiting.
6. **Latency.** Median today is 57 ms (B). What do `n + 1` COUNTs and up to two extra rungs
   add on 545 documents, and at 5,000? If the per-term COUNTs dominate, switch to the `temp`
   fts5vocab table (§4) or cache df per reindex generation (invalidated in `reindexLocked`).
7. **Is the 2.2 ceiling exact under column weights for every rung?** The derivation
   (Context, item 2) reads the 3.41.2 source; a unit test should assert `|score| < Ceiling`
   over a fixture before `quality` is trusted in calibration.
8. **Which clock does a future time filter use** (§1)? Session start, last message, daily file
   name, or knowledge mtime, per kind. Separate ADR.

## Rollout

1. **§1** — reject `since`/`until`, remove them from the spec. No dependencies; ship alone.
2. **§8** — the `memory_search` fingerprint case. Independent, small; makes the existing
   advisory work.
3. **§2 + §3** — the ladder, single-phrase terms, OR-rung pruning, zero floor. Needs the replay
   in Open question 5 before release.
4. **§4 + §9** — term stats, conjunctive count, ceiling, all summary fields, and
   `distinct_fingerprint_rate` / `saturated_rate`.
5. **§5 phase 1** — fact line, advisory note, `would_gate` logging.
6. **Calibrate** (Open question 1), answer Open question 2, then decide phase 2.

Steps 1–2 alone would have stopped Incident B at about call three. Nothing here needs a
`marble.db` or `memory-index.db` schema change.

### Testing

**Unit — `internal/memsearch`** (fixture index, extending `memsearch_test.go`):

- `BuildQuery` emits each term once, the last as `"t"*` only. Ranking is invariant to term
  order (new test; today's behaviour fails it).
- Ladder: a fixture where 3 documents contain all terms and 50 contain one returns exactly the
  3, `Rung="and"`. Remove one term from two of them and the all-but-one rung fills. A query
  with no co-occurrence reaches `or` with `Relaxed=true`. A query matching nothing returns
  zero hits.
- OR pruning: with a term in ≥ N/2 of the fixture, no OR-rung hit matches only that term, and
  no hit has `|score| < 5e-5`.
- `TermStats`: df from MATCH COUNT equals a brute-force count over `mem_doc`. A `temp`
  fts5vocab table can be created on the modernc build (guards §4's alternative).
- `|score| < Ceiling` for every hit across the fixture (Open question 7).
- Existing `TestSearchRanksRareTermAboveCommonTerm`, `TestSearchPhraseFirst`,
  `TestSearchPrefixOnLastTerm` still pass.

**Unit — `internal/tools`:**

- `memory_search` with `since` or `until` returns an error mentioning both and records
  `rejected_args`. Without them it behaves as before.
- `ToolFingerprint("memory_search", …)` is equal for argument sets that differ only in term
  order, case, or stopwords; three such calls with identical results produce the repeat note.
- The check fires on a fixture shaped like B (all terms > T, `and_hits ≥ max`) and not on one
  shaped like `azure trusted signing`. The fact line is present in `memorySearch` text and
  absent from `MemoryHits` output.

**Replay (manual, on rini, before step 3 ships):** the three queries in Context, each recording
rung, `and_hits`, ranks of the known answer documents, `would_gate`, and latency. Pass
criteria: the A answers stay in the top 10; `azure trusted signing` keeps them at 1–3 with
`would_gate=false`; `mcp server internet` reports `would_gate=true`.
