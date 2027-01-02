# Marble

**Marble** is a small, ownable **agent harness** written in Go. It talks to **OpenAI-compatible** model endpoints (local and/or keyed cloud), runs a tool-using agent loop, and exposes a multi-session web UI.

> **MVP status.** Marble is intentionally minimal. A process-wide CLI model is always available as fallback; additional models live in a **Settings catalog** (per-session + optional cron pin). Optional **Google OAuth** allowlist (shared full-admin sessions) and a **single writer** per memory directory. Expect sharp edges; design decisions live in [`adr/`](adr/).

## What's new in v0.4.54

Highlights since **[v0.4.53](https://github.com/rendicott/marble/releases/tag/v0.4.53)**. `marble.db` moves to schema **v19** (v18 adds `payment_profiles`, v19 adds `continuation_jobs`); the memory index stays at **v2**. Restarts reconcile persisted continuations.

- **`computer_ax` — accessibility tier for peers**: new `computer_ax` tool (`list|state|click`) over a peer's AT-SPI/UIA/AX tree via cua-driver. Captures native window chrome that CDP and screenshots cannot see (the Chrome PaymentRequest / Google Pay sheet is the motivating case). `peerhub.Caps.A11y` advertises the capability; peers without it are unaffected.
- **Payment profiles (ADR-0045)**: `payment_profiles` + `payment_fill` — saved cards live in an oscrypt vault (never sqlite, never the transcript). Filling a PAN/CVV is **origin-gated**: keystrokes only enter frames whose host is on the processor allowlist (Stripe, Google Pay, PayPal, Braintree, Shift4, Adyen, Authorize.net, Square, Worldpay, Checkout.com). Card fills are confirm-gated (`risk=money`) before any keystroke; contact-only fills skip the gate. Settings → Payments manages profiles and the allowlist.
- **`call_agent_process` waits in-process** when `background:true`: the tool blocks on the child's exit and returns the finished result instead of forcing poll turns. `wait:false` detaches to the harness's `OnFinish` callback (no `schedule_continuation` needed).
- **Continuations survive restarts**: `schedule_continuation` jobs are persisted; on boot, overdue-but-recent jobs fire late with an explicit note, stale ones and `wait_for_task` jobs are marked lost truthfully.
- **Model health is real**: health is marked from successful turns as well as probes (`ModelOK()`), `/api/health` exposes `model_ok`, and cron records `skipped_limp` reasons.
- **Model fallback chain**: Settings → Models (or `PUT /api/models/fallback`) holds an ordered fallback chain. On a model-unavailable error a turn advances down the chain and stays there for the rest of the turn; a per-session chain overrides the global one.
- **Clerk purge includes open/idle sessions**: "Purge stale" now sends `include_active:true` (closed-only was the old silent behavior); busy and system sessions are still skipped. Bulk purge modal + `POST /api/clerk/purge`.
- **Message queue**: messages that arrive while a turn is running are queued rather than dropped; background task callbacks enqueue instead of interrupting.
- **Skill-activation charms**: tool messages carry a `Skill` field and turn events carry `Skills`.

## What's new in v0.4.53

Highlights since **[v0.4.52](https://github.com/rendicott/marble/releases/tag/v0.4.52)**. No schema change. `marble.db` stays at schema **v17**, the memory index at **v2**.

- **Three new UI themes** (ADR-0032): Settings → UI now offers **midnight** (deep blue-violet dark, periwinkle/cyan accents), **sepia** (warm aged-paper light, rust-brown/umber accents), and **oled** (pure-black dark, minimal `#1f1f1f` borders, bright cyan/teal accents). Full token parity with the existing palettes, swatch previews in the picker, cookie whitelist extended, and the boot/settings scripts now classify midnight and oled as dark `color-scheme` so native scrollbars and form controls match.

## What's new in v0.4.52

Highlights since **[v0.4.51](https://github.com/rendicott/marble/releases/tag/v0.4.51)**. No schema change. `marble.db` stays at schema **v17**, the memory index at **v2**.

- **ADR-0044 P3 — credential sync**: new `browser_credentials` tool (`list|lookup|fill|store`) over the managed profile's Chrome vault. `store` is confirm-gated (`credential_write`) and writes `Login Data` (OSCrypt via D-Bus keyring, `peanuts` fallback, `scheme=1` form creds) so Google Password Manager syncs the change to every device. `fill` decrypts in-process and types with native key events — the secret never enters the transcript. `browser_act type` gains `mode:"native"` so Chrome's save-password heuristics fire. `password` args are redacted in transcripts, events, and `tool_log`.

## What's new in v0.4.51

Highlights since **[v0.4.50](https://github.com/rendicott/marble/releases/tag/v0.4.50)**. No schema change. `marble.db` stays at schema **v17**, the memory index at **v2**.

- **Popup tabs are first-class**: `window.open` targets (OAuth popups, email "Change Password" links) are auto-detected and activated, so `browser_snapshot` / `browser_act` see them without any prompt. `browser_tabs` gains `activate=<id>`; `snapshot`/`act` accept `tab=<id>` to read or drive a background tab without switching focus.
- Per-session active-tab state (`internal/browser/session.go`): tabs opened by a session's page become that session's target; closing it falls back to the most-recently-focused tab.

## What's new in v0.4.44

Highlights since **[v0.4.43](https://github.com/rendicott/marble/releases/tag/v0.4.43)**. No schema change. `marble.db` stays at schema **v16**, the memory index at **v2**.

### Codex as a subprocess agent (`format=codex`)

`call_agent_process` learned a fourth driver: OpenAI's **Codex CLI** (`codex exec`), alongside grok, claude, and opencode. A session can now be locked to codex from the route picker, or a single turn routed to it.

- **Headless by construction:** `--json` event stream, `approval_policy="never"`, and codex's own `workspace-write` sandbox — writes stay inside the call's cwd, and nothing can stall waiting on a TTY approval.
- **Subscription billing:** under the default `env_mode="subscription"`, API-key and endpoint vars are withheld, so codex uses its own `codex login` (device-code) credentials — no Marble key is spent.
- **Liveness from real state:** the JSONL `thread.started` id is matched against `~/.codex/sessions/YYYY/MM/DD/rollout-*<id>.jsonl` mtimes, so a poll reports whether the child is actually working, not just whether its process exists.
- **Parser hardening:** final answers are taken from `phase:"final_answer"` items (commentary and partial `item.started` rows ignored), `turn.failed`/`error` events surface as the task error, and a transport `error` followed by `turn.completed` is treated as a successful retry.
- **Operator-controlled safety:** `--sandbox`, `-c`, and cwd flags are no longer accepted from per-call `extra_args` — only from the preset's `default_args`, so a model can't escalate its own sandbox.
- Presets seed for codex on a fresh install; on an existing install, Settings → Agents **Detect** or **+ Add preset** adds it.

## What's new in v0.4.43

Highlights since **[v0.4.42](https://github.com/rendicott/marble/releases/tag/v0.4.42)**. No schema change. `marble.db` stays at schema **v16**, the memory index at **v2**.

### Recover long sessions: `/trim`, and a paged transcript

A session that accumulates tens of thousands of rows lags the UI regardless of how healthy its token budget is. Auto-compaction only rewrites the **model** projection; the transcript the browser renders and the API marshals was never trimmed, so a runaway poll loop could leave a session at 14,000 messages and 6.6 MB while the model sat comfortably under budget.

- **`/trim [N]` in the composer.** Collapses old tool rows into one-line stubs and keeps the last `N` trailing rows untouched (2–500, default 80). Unknown `/commands` now show usage instead of being sent to the model as a prompt.
- **Rows are replaced, not deleted.** Ids stay stable and nothing is reordered, so a trim is safe to repeat and survives reload. The count goes **up by one** — the digest row. Original bodies move to `backups/trim/<id>/`.
- **Trimmed rows leave the model context entirely**, rather than reappearing as thousands of stubs. A single `[compacted history]` digest replaces them.
- **`GET`/`POST /api/sessions/{id}/trim`.** `GET` is a dry-run preview and mutates nothing; `POST` applies, taking `{"keep_last":N,"summarize":bool,"dry_run":bool}`. Busy is `409`, closed is `400`, unknown is `404`.
- **The transcript is now paged.** `GET /api/sessions/{id}` accepts `?limit=&before=` and reports `total`/`has_more`; with no parameters the response is unchanged. The UI fetches a 200-row tail on open, a 50-row page while polling, and prepends older pages on scroll-up. Measured on a 3,000-row session: **1.21 MB full → 17 KB per poll**.
- **Oversized sessions trim themselves open**, once, when you first load them.
- **A runaway tool loop is now bounded.** Tool rows are counted per human message across auto-continue, so a single turn can no longer mint fourteen thousand of them. `--max-tool-iters` alone did not stop this, because auto-continue restarts that budget.
- **The info modal reports what a trim did.** `GET /api/sessions/{id}/info` gains a `trim` block, rendered as a **Transcript trim** section only when the session has been trimmed: transcript rows, rows the model actually receives, rows stubbed, rows kept verbatim, and a per-role table. Because a trim leaves the row count nearly unchanged, the sidebar's message count and the digest's "kept the last N" are both easy to misread — on a session trimmed at 300, 1,254 rows remain in the transcript while the model projects 274.

## What's new in v0.4.42

Highlights since **[v0.4.41](https://github.com/rendicott/marble/releases/tag/v0.4.41)**. No schema change. `marble.db` stays at schema **v16**, the memory index at **v2**.

### Fork a session from the composer

A **Fork** button sits beside Send. It copies the current session into a new one and, if the composer has text or attachments, posts them as the new session's first turn.

- **The context comes along.** The fork inherits the transcript, model and provider, agent preset, agent cwd, reasoning effort, image limit, sinks and subprocess context. The new session's `parent_session_id` points at the source, and its title is `Fork · <source title>` capped at 120 runes.
- **Empty composer forks silently.** With nothing typed, no turn starts — the button only creates the session. With text, that text becomes the first user message of the fork.
- **`POST /api/sessions/{id}/fork`** takes `{"content":"", "attachment_ids":[], "agent_preset_id":""}`, all optional, and answers `201` with `{"session": …}`. A busy source is `409`, an unknown one `404`, a closed one `400`. The source session is never modified.
- **The route carries an operator session.** It sits with the other `/api/sessions/{id}/…` subroutes and is not on the public path list.

### Earlier — v0.4.41

Highlights since **[v0.4.40](https://github.com/rendicott/marble/releases/tag/v0.4.40)**. No schema change. `marble.db` stays at schema **v16**.

### Workspace explorer file picker

The workspace file explorer (ADR-0004) already uploaded by drag-and-drop. On a touch device, or when a drag is awkward, there was no way to choose a file. The toolbar now has an **Upload** button beside Refresh.

- **Pick any file type.** The control is a normal file input with no `accept` filter, so csv, xlsx, parquet, zip, and other extensions can be chosen. Upload still goes to the open folder through the same path as a drop. The server accepts any type and any extension and enforces only the **50 MiB** per-file cap.
- **Drag-and-drop is unchanged.** Dropping files on the dialog still uploads them into the current folder.
- **Binaries are for the shell, not `file_read`.** `file_read` requires valid UTF-8, so an uploaded xlsx, parquet file, or archive is not readable that way. The bytes are on disk, and `shell_execute` and `computer_exec` can read them. An uploaded spreadsheet can be processed with `python3` and openpyxl, or with the harness's own tooling.

### Earlier — v0.4.40

Highlights since **[v0.4.39](https://github.com/rendicott/marble/releases/tag/v0.4.39)**. No schema change. `marble.db` stays at schema **v16**.

### Subprocess timeout limits are a setting

Operators change the `call_agent_process` wall-clock window while the harness is running. The values land in `$MEMORY/agent_process.json` and the live manager. The next subprocess launch reads them. A launch already in progress keeps the deadline it started with.

- **PUT `/api/settings/agents/limits`** with `{"default_timeout_sec":900,"max_timeout_sec":3600}`. Each value must be from 60 to 7200, and `max_timeout_sec` must be at least `default_timeout_sec`. Zero and negative values are rejected with that range in the error. The response is the agents document; `caps.default_timeout_sec` and `caps.max_timeout_sec` are the saved window. The route sits with the other agent settings routes and requires an operator session.
- **The next launch uses the new cap.** `RunSync` and `StartBackground` clamp through `max_timeout_sec` at start time. A `timeout_sec` above the cap is reduced to the cap. It does not fail the call. Omitted `timeout_sec` uses `default_timeout_sec` (shipped default 900). The cap itself ships at 1800 and can be raised as far as 7200.
- **Settings → Agents** shows the current default and max next to the other caps. This page's editor for those two numbers is still to come; the write path today is the PUT above.
- **`call_agent_process` `timeout_sec`** tells the model the same bound: default 900s, capped by `max_timeout_sec` from `agent_process.json`, configurable up to 7200, and clamped when the request exceeds the cap.

### Earlier — v0.4.39

Highlights since **[v0.4.38](https://github.com/rendicott/marble/releases/tag/v0.4.38)**. `marble.db` stays at schema **v16**. The memory index (`$MEMORY/memory-index.db`) moves to schema **v2**. Opening an older index rebuilds its search table from the markdown text already stored in it. You can still delete the file; the next start or search rebuilds it from the trees. State export does not copy it.

### memory_search stops widening a query that already failed

**What the model is shown changed.** v0.4.38 ranked every file that contained any query word and returned a twenty-token snippet. A common word filled the page. `since` and `until` were accepted and ignored, so one session bisected a time window that did nothing. When the answer was in the page, the excerpt was too short to read.

- **The query runs a ladder and stops when it has enough.** First every content term is ANDed. If that returns fewer than 3 hits, the term with the lowest IDF is dropped and the rest are ANDed. If that is still short, the query falls back to OR. A phrase match still ranks above the rest and is not a gate. The last term is a prefix once. It is no longer also matched as an exact term, which had doubled its weight and made word order change the ranking. Telemetry adds `rung` (`and`, `all-but-one`, or `or`), `relaxed` (true when the rung is not `and`), and `ladder_queries`.
- **`since` and `until` are an error.** The index has no time column. Passing either argument returns an error and no hits. The error says these arguments used to be accepted and silently ignored, and that a date narrows by `daily/YYYY-MM-DD.md` paths or by fetching the file and reading its date front matter. The rejected values are still stored on the summary as `since` and `until`. Both arguments are gone from the tool schema.
- **Weak hits drop relative to the best hit.** bm25 scores are negative, and more negative is better. A hit stays when `score <= leader * 0.35`. The best hit is always kept, and so is every title hit, so a real answer with a weak body score is not discarded. The page is still capped at `max_results`. Telemetry adds `dropped_weak` and `leader_score`.
- **A query that matches too much of the corpus is labelled.** For each content term, document frequency is a quoted MATCH count. IDF is FTS5's own formula, `ln((N - n + 0.5) / (n + 0.5))`, floored at 1e-6. A term is distinctive when its share of the index is under 13.5%. `MARBLE_MEMSEARCH_GATE` is `off`, `advisory`, or `cap`. The default is `advisory`. `off` records the facts and changes nothing. `advisory` prepends one line and still returns the full page: `low discrimination: no term is distinctive ("mcp" in 290/545 notes, 53%); add a specific name.` `cap` adds that line and keeps 3 hits, except every title hit is kept and the page may grow to 5, so a title hit that ranked 4th or 11th is not hidden. Nothing is refused. Telemetry adds `term_df`, `max_idf`, `mean_idf`, `would_gate`, `gate_reason`, and `gate_mode`.
- **A score band is printed only when the query can support it.** Each hit's summary carries `score_norm`, `|bm25|` divided by the sum of the content-term IDFs, clamped to 1. On a distinctive query the tool text prefixes `[strong]` (0.60 or more), `[partial]` (0.30 or more), or `[weak]`. A query that is not distinctive prints no band. A flat plateau normalises to a high number, and that number would read as confidence. `score_spread` and `plateau` (spread under 10%) are logged and never printed.
- **Negations stay in the query.** `not`, `no`, `never`, `without`, `except`, `unless`, `cannot`, `nor`, and `none` are not stopwords. Dropping `not` inverted a real query. FTS5 cannot express NOT on the OR rung, so these stay ordinary terms, `negations_present` is set, and in `advisory` or `cap` the result ends with `negation present ("not") but the index cannot express NOT — verify the results.`
- **The excerpt is the section.** The line is still `path: …excerpt…`. The window walks back from the first match to the nearest heading and returns that heading plus the paragraph that contains the match, capped at 400 characters, with an ellipsis where the text was clipped. `snippet()` is the fallback when the match cannot be located. `memory_fetch` takes an optional `heading`: the section whose heading contains that text, or the whole file with a note when nothing matches.
- **The same query is one query.** `query_fingerprint` is the first 12 hex characters of the sha256 of the sorted content terms, the scope, and the sorted tags. Word order, `since`, `until`, and `max_results` do not change it. The turn's repeat note and `consecutive_same_args` compare that fingerprint when the summary has one. Rows from before this release still compare `args_json`. `distinct_query_rate` uses the same identity, so six searches that only jitter a time bound count as one query. `args_json` in the log stays the raw arguments. `--anti-repeat-n` still defaults to 0.
- **Porter stemming.** The index tokenizer is `porter unicode61 remove_diacritics 2`. A query for `signing` matches a note that only says `signed`. Schema v2 drops the old search table and rebuilds it from the stored document text, so existing notes match on the next open. There is no `marble.db` migration.

### Earlier — v0.4.38

Highlights since **[v0.4.37](https://github.com/rendicott/marble/releases/tag/v0.4.37)**. `marble.db` stays at schema **v16**. The search index is a new file, `$MEMORY/memory-index.db` (its own schema v1). It is created on startup and filled by a background reindex. You can delete it at any time; the next start or search rebuilds it. State export does not copy it.

### memory_search is ranked, and it reaches the whole store

**Result ordering changed.** `memory_search` used to return the first files it came across in directory order. It now returns files ranked by relevance, best first.

The old search walked `session/` alphabetically. A file counted as a hit if it contained *any one* word of the query, and the walk stopped once `max_results` files had matched. A common word such as "windows" matches nearly every file, so the quota filled within the first twenty or so files and the walk ended there. Files later in the tree were never opened, and `daily/` and `knowledge/` were reached only when `session/` came up short. The v0.4.35 tool log measured one session: 33 searches in 32 seconds, every one returning exactly `max_results`, 0 useful results, and no file opened past #26 of 223. The three notes that held the answer were at #183, #193 and #196.

- **SQLite FTS5 with BM25 scoring.** This uses the SQLite driver Marble already ships, so there is no new dependency and no CGO. Title matches weigh 12×, heading matches 6×, body matches 1×. A rare word now outranks a common one. A file late in the tree ranks the same as one early in it.
- **The query is cleaned before it is matched.** Words like *the*, *is*, *of* and single letters are dropped. A query made only of those returns `no matches` and searches nothing. Every remaining word is quoted, so FTS5 operators typed into a query (`NEAR`, `AND`, `*`, `-`, `^`, `"`) are treated as plain text. A match on the whole query as a phrase ranks above the rest. The last word also matches as a prefix.
- **Excerpts come from the match itself.** Each line is still `path: …excerpt…`. The excerpt is now taken from around the best-matching words, not from wherever the first query word first appears.
- **`max_results` defaults to 10 and is capped at 25.** The old default was 20 with no cap. Now that results are ranked, fewer of them are needed, and each one costs prompt tokens. The argument schema (`query`, `since`, `until`, `tags`, `scope`, `max_results`) is unchanged. `since` and `until` are still recorded but not applied, same as before.
- **The index stays current.** On startup it does one full reindex in the background. After that, a search reindexes when the index is more than `--memory-reindex-age` old (default `60s`). Only files whose mtime or size changed are read again, and files that were deleted are dropped from the index. One reindex on the search path runs for at most 2 seconds; anything left over is picked up by the next search and logged as `reindex_partial`. `memory_write` marks the index stale, so a note you just wrote shows up in the next search.
- **Degraded mode is labelled.** If the index cannot be opened or queried, the search falls back to the old linear walk. It logs `memory_search_degraded`, the summary records `"degraded":true` with the reason, and the text the model sees starts with a `[degraded: …]` line.
- **Telemetry adds keys and renames none.** Every key from v0.4.35 is still there. New keys: `match_expr`, `phrase_expr`, `terms`, `stopwords_dropped`, `hits`, `docs_indexed`, `index_age_sec`, `reindexed`, `engine` (`fts5` or `linear`) and `degraded`. Each entry in `docs` adds `score` (bm25, negative, lower is better), `title_hit` and `kind`. `docs_scanned` is now the number of indexed files in scope. `GET /api/tool-log/stats` adds `distinct_query_rate`: distinct (session, arguments) pairs divided by the call count. Six identical searches give 1/6.
- **Two admin endpoints, operator auth only.** `GET /api/memory-index` returns `docs`, `by_kind`, `bytes`, `index_file_bytes`, `last_reindexed_at` and `age_sec`. `POST /api/memory-index/reindex` runs a full reindex and returns the report: walked, touched, added, updated, unchanged and deleted counts.

### Earlier — v0.4.37

Highlights since **[v0.4.36](https://github.com/rendicott/marble/releases/tag/v0.4.36)** (no schema change). No migration needed; `result_summary_json` already exists. shell_execute now records its outcome: the tool log summary carries the exit code, the duration, whether the process was killed for the tool timeout or because the turn stopped, whether it timed out, the stdout and stderr sizes, and the timeout that was used. Empty stdout and stderr mark the summary empty. A non-zero exit stays ok. `GET /api/tool-log/stats` adds `timeout_count` next to `error_count`, counting rows whose summary contains `"timed_out":true`. The text the model sees is unchanged.

### Earlier — v0.4.36

Highlights since **[v0.4.35](https://github.com/rendicott/marble/releases/tag/v0.4.35)** (no schema change). No data migration.

### Every-turn context reaches preset-routed sessions

Settings → Prompt writes `$MEMORY/soul.md`. Marble-model turns re-read that file on every model call, so an edit is in effect on the next turn. A session locked to an agent preset takes another path. `runRoutedTurn` builds the subprocess prompt from the transcript and the preset context, and that block did not include `soul.md`. The preset agent's own project instructions were the standing context, so the same edit showed up in a new Marble-model session and left the routed session unchanged.

- **Routed turns read `soul.md` from disk each turn.** The text is prepended to that turn's subprocess context under the heading "Every-turn context (soul) — from harness settings, applies to this turn only", and the context marker lists `soul`. A blank file leaves the block as it was. A harness with no memory store leaves it as it was. Saving the prompt does not require a restart.
- **Each turn records the version it sent.** One `prompt_soul` session event on the Marble loop and one on the routed subprocess. The line is `soul_sha=<first 12 hex chars of sha256> chars=<unicode count> source=loop|subprocess path=soul.md`. The sha is of the `soul.md` bytes read for that turn. The soul text is not written to the event. A blank file, and a system-agent session on the Marble loop, record the empty digest (`e3b0c44298fc`, 0 chars). `GET /api/prompt` adds `soul_sha` and `soul_chars` for the file as it stands. The previous fields are unchanged.

### Earlier — v0.4.35

Highlights since **[v0.4.34](https://github.com/rendicott/marble/releases/tag/v0.4.34)** (schema **v16**, additive: `tool_call_log`). No data migration. The new table is created on startup.

### Tool calls are now recorded

Search behaviour is unchanged. Matching, ordering, and the text `memory_search` returns are the same as v0.4.34. This release exists to establish a baseline: what was asked, what came back, how long it took, and how often the same arguments were asked again.

- **One row per tool call.** `tool_call_log` stores the session, a per-session sequence, the time, the tool name, the call id, the arguments JSON verbatim, a result summary when the tool provides one, whether the call succeeded, the error text, the wall-clock latency, the result size, and the hit count. A failed call is still a row (`ok` 0, the error text, the arguments, and the latency). Writing the row never fails the turn; an insert error is ignored.
- **`memory_search` is the first tool with a summary.** The summary carries the hit count, whether the result was empty, and for each document the path, whether the phrase matched, which tokens matched, and the file size. It also records how many documents were scanned, how many were rejected for tags, and the search time. Other tools record size and latency only.
- **Two read-only endpoints, operator auth only.** `GET /api/tool-log?session_id=&tool=&since=&limit=` returns rows newest first. `limit` defaults to 100 and caps at 1000. `GET /api/tool-log/stats?tool=&since=` returns the call count, the error count, the empty-result rate, a hit-count histogram, the mean and median latency in milliseconds, the median result size, how many times the same session repeated the same arguments back to back, and the ten document paths that appeared most often in summaries.

### Earlier — v0.4.34

Highlights since **[v0.4.33](https://github.com/rendicott/marble/releases/tag/v0.4.33)** (no schema change). Pairs with **[marble-desktop-peer v0.2.7](https://github.com/rendicott/marble-desktop-peer/releases/tag/v0.2.7)**. No data migration.

### Keystrokes could land in a different app and still look successful
A click is allowed to move focus — that is how the next `type` learns its target. What followed was not. A `type` or `key` that the peer delivered to some other app (a browser it had just raised, a dialog that stole the window) came back `ok: true`. The stolen focus repainted the region, so `ui_unchanged` stayed false, and the harness reported success for text that never landed.

- **Focus drift is a failure.** After `type` or `key`, when the peer names a `focused_app` and it is not the app that was frontmost before the action, the result is `ok: false` with `focus_changed`, `typed_into`, and `expected_app`. The hint says the text did not land. An empty focus report is not treated as a change — there is no window to name, so failing it would be a guess.
- **The tool schema gains `expect_app`.** It names the app that must be frontmost to receive this input. Peer v0.2.7 activates that app, refuses when it cannot, and stops activating a browser before keystrokes. An older peer ignores the field. If it still reports `focused_app`, a real drift fails the action; if it reports none, the action is left as it was. The loop degrades instead of requiring the new peer.
- **Clicks may still move focus.** The check is on the keystrokes, not the click. `focus_changed` counts as a computer failure for the anti-repeat path, same as `ui_unchanged`.

### The model was told to look at an image the cap had already dropped
Every screenshot carried a standing order: the image parts above are the peer screenshot, and the model must not claim it cannot see them. That sentence was stored on the tool result and rebuilt on reload. The per-request image cap then dropped the image and left the sentence. A blob that failed to load did the same — `[missing attachment …]` underneath a line that said the pixels were right there. A redundant-screenshot skip pointed at the same dropped id.

- **The order is outbound-only.** It is appended when a tool message still has an image part after the cap and after the blob has loaded. A dropped image, or a missing blob, does not get it. A user upload never did, and still does not.
- **A dropped image says it was NOT sent.** The placeholder names the attachment and says a fresh screenshot is required. It does not tell the model to look at pixels that are not in this prompt.
- **The skip checks the retained window.** Each request records which attachment ids survived the cap, and how many image parts the latest user message kept. A just-taken shot is treated as still visible only when it fits the slots that remain. Until that window has been recorded, the skip does not fire.

### Earlier — v0.4.33

Highlights since **[v0.4.32](https://github.com/rendicott/marble/releases/tag/v0.4.32)** (no schema change).

### An OAuth-only remote MCP server can now sign in
HTTP MCP servers were reachable only with a static header. That is fine for a server that hands you an API key and useless for the OAuth-only ones — Product Hunt, Linear, Notion, Sentry, and GitHub's remote server all answer a bearer-less call with `401` and expect a browser round-trip. `mcp.json` could describe `headers`, so the config validated, the connection failed, and nothing in the UI could say why.

- **Discovery runs off the challenge, not a guess.** On `401` Marble reads `WWW-Authenticate` for `resource_metadata=`, fetches the protected-resource document, then the authorization-server metadata — RFC 8414 first, OIDC second. Both the path-suffixed and root well-known forms are tried, which is what Product Hunt actually serves (`/.well-known/oauth-authorization-server/mcp/oauth`).
- **Dynamic client registration plus PKCE S256.** A public client (`token_endpoint_auth_method: none`), `authorization_code` + `refresh_token`, no secret to hold. `mcp.json` keeps a Cursor-compatible `auth` block for servers that want a pinned `client_id`/`client_secret`/`scopes` instead.
- **Pasting the redirect is the primary path, not the fallback.** This UI is normally driven from a phone over Tailscale, so a loopback callback on the harness host will never be reachable. The flow opens a listener anyway *and* accepts the full redirect URL pasted back into the settings pane. The state check is real: a stale or forged redirect is refused without cancelling the pending login.
- **Tokens live in `$MEMORY/mcp-oauth.json`** — `0600`, atomic temp-file rename, keyed by normalized endpoint URL. Refreshed shortly before expiry and once more on `401`, then the request is retried; anything still unauthorized returns a typed error that names the authorize URL, so the model is told to send you to Settings rather than reporting a vague tool failure.
- **A Connect button that appears even when the server looks healthy.** Product Hunt serves `initialize` and `tools/list` unauthenticated and only `401`s on a real tool call, so a healthy connect does not mean signed in — Connect, Reconnect, and Forget token are offered whenever a token is absent or stale.

Verified against Product Hunt's live metadata and a fake authorization server in tests (discovery, registration, both completion modes, refresh, forged state, reconnect). Client ID Metadata Documents are deliberately out of scope — DCR covers the providers that matter.

### Copy a whole reply
Fenced code blocks had a copy button; the reply around them did not, so lifting an answer off a phone meant selecting a bubble by hand. Assistant bubbles now carry a Copy control beside the speak button, and it copies the **raw markdown** — paste it into a file and the headings, lists, and code fences survive instead of arriving as flattened text.

### Earlier — v0.4.32

Highlights since **[v0.4.31](https://github.com/rendicott/marble/releases/tag/v0.4.31)** (no schema change).

### `/api/health` now reports watch state
`v0.4.31` shipped durable watches but left them invisible to a probe: `/api/sessions/{id}/pending` knew every live watch while `/api/health` said nothing, so monitoring the exact feature just released was blind.

- **One grouped query, never a table walk.** `watch_by_status` counts rows per status plus a `total`; `watch_count` is the live set (`pending` + `running`) — the same rows the `/pending` chips show; `watch_total` is all rows ever.
- **State a probe can act on.** `watch_enabled`, `watch_stopped`, and `watch_db_writable`, so a read-only or stopped manager is visible rather than silent.
- **A nil manager answers truthfully** (`watch_enabled: false, watch_count: 0`) instead of omitting the keys.

Verified against a live harness on three durability paths — normal wake, graceful `harness_shutdown` on SIGTERM, and hard `harness_crash` where no shutdown handler runs and boot reconcile does the redelivery alone.

### Earlier — v0.4.31

Highlights since **[v0.4.29](https://github.com/rendicott/marble/releases/tag/v0.4.29)** (schema **v15**, additive: `watch_jobs`). Design: [ADR-0040](adr/0040-tool-result-continuation-and-edit-normalization.md), [ADR-0041](adr/0041-async-watch-obligations.md).

> `v0.4.30` published no binaries: its release build failed on a flaky test — `TestInstantExitStillWakesOnce` armed ten `exit 0` watches back to back against the background-task cap of 8 per session, and the CI runner did not reap them fast enough. The test now arms six. `v0.4.31` carries the same content plus that repair, so install `v0.4.31`.

### A command that finishes later now wakes you ([ADR-0041](adr/0041-async-watch-obligations.md))
`shell_execute` + hope was the old way to run a CI build, a deploy, or a long migration whose outcome is only needed in the *next* turn. If the agent forgot to schedule a continuation, the work finished into silence. There is now one tool for it: `watch`, with `action=create|status|list|cancel`.

- **The verdict is the exit code.** `watch create` starts the command through the existing background-task path (policy-checked) and returns a watch id at once; you are woken when it exits. Use invocations that set a code: `gh run watch --exit-status`, `kubectl rollout status`. Default deadline 3600 s, max 86400 s; on expiry the command is killed and you are still woken.
- **Durable, because the point is to outlive the turn.** New schema v15 `watch_jobs`. A restart is the normal way a harness dies, so on boot every `pending`/`running` row moves to `lost` with `end_reason=harness_crash` and the session is woken; on SIGTERM rows are marked `harness_shutdown` *before* tasks are killed, so a `terraform apply` cut in half is reported as interrupted, not failed. The prompt says which of the two happened.
- **No watch may end silently.** Success, failure, expiry, cancellation by the agent, cancellation from the UI, and harness restart each produce a message. A closed session cannot receive one; that outcome is recorded as `undeliverable`, shown as a warning row, and mirrored to sinks as a new `watch_undelivered` kind.
- **Refuses rather than pretending.** With an unwritable database `create` errors instead of arming a continuation that memory will not outlive.
- **Four channels, only two load-bearing.** The tool description names the situations and the competitor it beats; a standing advisory line keeps an existing watch in view every turn while it is pending or running; a turn-end note and the sink event are operator-facing backstops.
- **A chip, on the existing `Notify` plumbing.** `⏱ watching CI v0.4.29 · 1m32s ✕` sits beside continuation and background-task chips. The ✕ cancels from outside any turn and wakes the session; `status` returns elapsed time plus a live tail, so the operator and the agent read identical facts. `/api/sessions/{id}/pending` gains a `watches` list and `POST /api/sessions/{id}/watches/{watchID}/cancel` backs the ✕.

### A truncated tool result can be resumed instead of re-read ([ADR-0040](adr/0040-tool-result-continuation-and-edit-normalization.md) D1)
Results were cut at `--max-tool-result` (32 000 chars) with `…[truncated N of M chars]` and nothing else, so a big `shell_execute` log or `file_read` had to be fetched again from the top — paying the same tokens twice.

- **The whole body spills, the head says where.** `.tool-results/<ts>-<tool>-<seq>.txt` in the workspace (inside the jail, readable by `file_read`), and a one-key-per-line marker: `spilled_path`, `spilled_bytes`, `next_offset`, `next_line`, `total_bytes`, plus a ready-made `resume:` call. `resume_mid_line: true` when a single enormous line left no clean break.
- **`file_read` gained `byte_offset`.** Its `offset` is line-based, so the byte resume point the marker names was unreachable through the tool it named. `limit` still caps lines after it; a mid-rune offset is a typed error, not a corruption.
- **Sub-cap results are byte-identical**, so the prompt prefix and cache key do not move.
- **Bounded.** 24 h / 50 files / 100 MiB, swept at startup and after every spill, never evicting the file just handed out. MCP tools and `computer_exec` inherit the same treatment, since they pass through the same clamp.
- **Scrubbed before the cut** — see the repairs below.

### Edits that miss on typography now land, and every edit shows its diff ([ADR-0040](adr/0040-tool-result-continuation-and-edit-normalization.md) D2)
A model pasting a curly quote into `old_string` used to get a bare "not found", then pay for a re-read and a second attempt. And `edit_file` answered `edited x.go (1 replacement(s))` — a claim, not evidence, so the model usually re-read to check.

- **Exact first, untouched.** A hit is byte-exact and the file is written exactly as before.
- **Only on a miss:** a glyph tier (curly quotes, en/em dashes, thin and no-break spaces, ellipsis), then a trimmed-line fallback that requires equal line counts. The result says which tier fired.
- **Ambiguity is a refusal.** Two candidates produce an error naming each line with an excerpt, never a guess. `replace_all` works in the glyph tier and is refused where trimmed-line matching would make it meaningless. CRLF regions keep their CRLF.
- **Read-before-edit is untouched and evaluated first.**
- **A unified diff comes back instead of a claim** — 3 lines of context, real LCS, capped at 4 KiB with a note; past the cap the edit is still applied in full. `apply_patch` keeps its atomic rollback and the same ladder per hunk.

### Coding agents use your login, not your key
`call_agent_process` and routed preset turns inherited the harness environment, Settings → Secrets included. An injected `ANTHROPIC_API_KEY` flipped Claude Code to metered API billing — *"Credit balance is too low"* while the subscription sat unused — and xAI's CLI reads `XAI_API_KEY` while Marble exports `GROK_API_KEY`, so the name mismatch alone reported "Not signed in". Both faults were in the spawn env, not the CLIs.

- **`env_mode: "subscription"` is the default.** Credential-shaped names (`*_API_KEY`, `*_AUTH_TOKEN`, `*_OAUTH_TOKEN`, `*_ACCESS_KEY_ID`, …) and endpoint overrides (`ANTHROPIC_BASE_URL`, `OPENAI_BASE_URL`, `CLAUDE_CODE_USE_BEDROCK`, …) are withheld, so the child uses its own login.
- **`env_mode: "inherit"`** hands over the full env, so a child can bill a key on purpose. Set it per call or in `agent_process.json`; a per-call value wins. A key named in a driver's `env` applies in either mode.
- **A typo is an error, never a silent inherit.** An unparseable value fails the tool path and degrades to `subscription` on the config path.
- **Subscription credentials pass:** `CLAUDE_CODE_OAUTH_TOKEN` (from `claude setup-token`) reaches the child — safe because the API key Claude Code would otherwise prefer is withheld.
- Shells, background tasks and MCP stdio servers still get every secret, unchanged. Task polls now carry `env_mode`, so a run's policy is visible.

### MCP servers stay alive past dial
Stdio servers were spawned with the *dial* context, which both callers cancel the moment dialing returns. Every `tavily` and `jev` child was killed milliseconds after logging "connected", while the cached `tools/list` kept health green — the failure surfaced much later as `write |1: broken pipe`. Lifetime is now owned by `Close()` (which SIGTERMs the process group), and `Execute` self-heals: a dead pipe is detected, the server respawned from the last config, and the call retried once.

### Smaller repairs
- **`file_read` panicked on a byte offset at end-of-file** — index out of range, exactly where a spill marker points when the cut landed on the last byte. It is now an explicit "end of file, nothing to resume".
- **Empty-file diffs invented a line.** A phantom empty line made an insert-only change report `@@ -1,1 +1,3 @@` instead of `@@ -0,0 +1,2 @@` and a trailing context line that did not exist. Insert-only and delete-only headers now count honestly.
- **The spill sweep under-counted.** The file it was told to protect was dropped from the eviction queue *and* from the tally while still on disk, so the directory settled at 51 against a 50 cap.
- **Secrets could land in a spill file in plaintext.** The scrub wrapped tool execution from the outside, while the spill was written inside it: the transcript showed `[secret:NAME]` and the disk showed the secret. Scrubbing now happens before the cut, so the head, the marker's byte counts and `spilled_bytes` all describe the same text.
- **The release workflow** pinned its macOS job to a runner image GitHub has retired.

### The instrument the rollout asked for
ADR-0040's rollout step 5 wants spill frequency and edit-tier rates monitored; there was no counter of any kind. One line per spill (`tools: spill <tool> -> <path> (N bytes)`) and one per normalized edit (`tools: edit <path> matched after <tier> normalization`) — logged once per `(path, tier)` and only *after* a patch has fully succeeded, so a rolled-back patch counts nothing. Exact-tier edits stay silent.

### Earlier — v0.4.29

Highlights since **[v0.4.27](https://github.com/rendicott/marble/releases/tag/v0.4.27)** (no schema change). UI fix only — no design doc.

> `v0.4.28` published no binaries: its release build failed on a `go vet` error in `internal/shellpolicy` (non-constant format string). `v0.4.29` carries the same chat fix plus that repair, so install `v0.4.29`.

### The chat stops falling back in landscape
On a phone, rotating to landscape used to throw the transcript a screen or more back into history, and nothing on screen brought it back. Three faults, one fix:

- **The bottom now holds through a reflow.** `#transcript` keeps its `scrollTop` while the viewport re-lays-out, so a view pinned to the bottom lands roughly a screen above it. The geometry-driven scroll event that followed also cleared the "following the bottom" flag, so streaming stopped following as well. On `orientationchange`, `resize`, and `visualViewport.resize` the pin is snapshotted before reflow and re-applied as layout settles (rAF ×2, then 160 ms and 300 ms fallbacks, because browsers settle at different times).
- **Deliberate reading is left alone.** During that settling window, scrolls caused by geometry cannot unpin the view; a touch, wheel, or key cancels any pending re-anchor, so a chat you scrolled up to read stays exactly where you left it.
- **A `↓ Latest` pill.** Floats just above the composer whenever you are off the bottom, and hides at it. It lives outside `#transcript`, so a re-render cannot destroy it, and shares the existing scroll/rAF path with the ▲/▼ turn nav rather than adding a second hot scroll listener. 44 px touch target, safe-area aware, labelled for screen readers.

### Earlier — v0.4.27

Highlights since **[v0.4.26](https://github.com/rendicott/marble/releases/tag/v0.4.26)** (no schema change). Design: [ADR-0039](adr/0039-harness-state-portability.md).

### State export/import — a harness can move
A dead disk or a dead network adapter no longer costs the memory directory. `marble-harness state export` writes a self-verifying `marble-state/v1` bundle; `state import` puts it on another machine.

- **Snapshot, not copy.** `marble.db` leaves through `VACUUM INTO` on a separate SQLite connection: no `db.Open`, so no `marble.lock` and no schema migration, and the live harness keeps serving turns throughout. `-wal`/`-shm` are never part of a bundle, and the snapshot is `PRAGMA integrity_check`ed before hashing.
- **Checksummed manifest written last.** Every bundled file carries SHA-256, byte count, and mode, alongside source host, workspace, DB schema version, and harness version.
- **Secrets stay home by default.** `$MEMORY/env` is not in a bundle. `--secrets=age --age-recipient age1…` encrypts it to `secrets.age` with [age](https://age-encryption.org) (`filippo.io/age`, in-process — no CLI dependency). There is no `--secrets=include`.
- **Import refuses rather than guesses.** Dry run by default; refuses a checksum mismatch, a live `marble.lock`, a bundle newer than the binary's schema, or an existing destination database. `--rewrite-workspace FROM=TO` moves `sessions.workspace` and the `md_path` prefix on a path boundary; transcript prose is reported, never rewritten.

### Earlier — v0.4.26

Highlights since **[v0.4.25](https://github.com/rendicott/marble/releases/tag/v0.4.25)** (no schema change). Design: [ADR-0038](adr/0038-context-overage-rescue.md).

### A context-full session is no longer a dead end
A 1M-token window was unusable because every request reserved the catalog's full `max_output` on top of the prompt, and because the token estimate is blind to image weight. Both faults are addressed, and a session stuck over the window can now be saved without a model call.

- **Output budget is clamped before every call.** `max_tokens` is `limit − estimate − margin`, so output can no longer crowd out the prompt. A fixed `limit/64` margin was measured and is not enough on a real transcript; the margin now scales with the observed provider-vs-estimate skew (1.10 until samples exist).
- **One typed retry.** A context-length 400 is parsed into `ContextLimitError` carrying the provider's own message count, and the request is retried once with `max_tokens` clamped to fit. A second 400 escalates instead of looping. A provider window larger than the catalog is recorded, not written back.
- **`overage-rescue`: deterministic, no model call.** When the prompt itself will not fit, `PlanRescue` hides whole rounds from the *model projection* only — images first, tool clusters kept paired, a monster message tail-stubbed — and leaves the transcript untouched. The keep-bit rides in the markdown (`<!-- model_omit: … -->`), so it survives a reload; a history-only trim does not. An unrecoverable case (fixed overhead alone exceeds the window) changes nothing and says so.
- **Reachable three ways.** `POST /api/sessions/{id}/overage-rescue` (409 while busy, archives before mutating, never starts a turn), `marble-harness overage-rescue` (dry run by default, refuses `-apply` while a live harness holds the lock), and a **Rescue context** button that appears in the composer only when the window is full.
- **Honest errors.** A context stop no longer says "send another message to resume". The bubble reads `Context overage`, the pill reads `context full`, and only wall-clock/iteration stops keep the old sentence.
- Every rescue archives the pre-image to `<memory>/backups/overage/<id>/<timestamp>.md`; a second run reports `noop` and writes no second archive.

### Earlier — v0.4.25

Highlights since **[v0.4.24](https://github.com/rendicott/marble/releases/tag/v0.4.24)** (schema **v14**):

### Search sessions
A magnifying glass replaces the eye in the top bar. Typing in the modal finds sessions by what was said in them, not just the title: "android" matches a session that only says "apk" and "gradle", through a small compiled alias table. No embeddings, no new dependency.

- Closed and system sessions are included. Results are capped at 20, ranked by match strength, with recency as the tiebreak.
- Sessions not yet flushed to disk stay searchable through an in-memory term set. A background sweep indexes the on-disk history and skips files that have not changed.
- Tool output is indexed only after secrets are scrubbed, and clipped. Thinking text is not indexed.
- The system prompt moved into Settings as its own tab. The eye and its modal are gone.

### Earlier — v0.4.24

Highlights since **[v0.4.23](https://github.com/rendicott/marble/releases/tag/v0.4.23)** (no schema change):

### Complex work fans out by default
The system prompt now tells the agent when to delegate, so a complex task no longer needs an explicit "use subagents" instruction.

### Signed macOS DMG (workflow only, needs secrets)
The release workflow can now sign the Darwin binary with a stable Developer ID, notarize it, and attach a stapled DMG to the release. It skips that job until the Apple secrets below are set, so current releases are unchanged.

- A simple question or a single small edit is still answered in the turn. That work is not fanned out.
- Several independent investigations, a multi-file build, or a long job starts its pieces together (`call_agent_process` in the background, or `start_background_task`) and schedules a `wait_for_task` continuation for each result the next step needs.
- A continuation prompt must say what to verify and what not to trust, not merely whether the task finished.
- The turn reports what it started and what it is waiting on, instead of blocking on polls.

### Earlier — v0.4.22

Highlights since **[v0.4.21](https://github.com/rendicott/marble/releases/tag/v0.4.21)** (no schema change):

### A default model for new sessions
Settings → Models has a **Default** checkbox beside each model. The choice is stored in the database.

- A new session starts on that catalog model when it is enabled and is a chat model.
- If the saved model is missing, disabled, or an image model, the new session uses the process default from harness launch.
- Existing sessions keep the model they already have. Image models cannot be the default.

### Earlier — v0.4.21

Highlights since **[v0.4.20](https://github.com/rendicott/marble/releases/tag/v0.4.20)** (no schema change):

### Chat attachments land in the workspace
A file pasted into chat was stored only under the Marble memory directory. The agent could see the image, but workspace tools cannot read that directory, so it could not archive the original file.

- When the message is sent, each pasted or uploaded file is copied to `.attachments/<session>/<message>-N.ext` in the workspace.
- The agent is told that path and can copy, hash, or archive the file with the usual workspace tools.
- If the copy fails, the turn still runs and the agent is told the original was not saved.
- Screenshots and files the agent attaches itself are unchanged. The memory directory stays closed to the shell.

### Earlier — v0.4.20

Highlights since **[v0.4.19](https://github.com/rendicott/marble/releases/tag/v0.4.19)** (schema **v13**, additive: `sessions.agent_cwd`):

### A project directory for grok, claude, opencode, and codex
Picking an agent from the route menu used to start it in the harness workspace. When that workspace is a home directory, and the session is new, the agent has no transcript and no repo, and it can spend minutes returning nothing.

- While an agent is selected, the composer shows **Project directory**, a path relative to the workspace (for example `projects/your-repo`).
- A folder open in the file explorer is filled in as a suggestion. It is saved when you press Enter in the field or when you send.
- If the field is empty and the workspace is not inside a git repository, the agent is not started. The reply names the directory and asks you to set one.
- The first turn tells the agent there is no earlier transcript, names the working directory, and names the git root when there is one.

Session info shows the same path. `PATCH /api/sessions/{id}` accepts `agent_cwd`.

### Earlier — v0.4.19

Highlights since **[v0.4.18](https://github.com/rendicott/marble/releases/tag/v0.4.18)** (no schema change):

### Secrets just work in the agent's shells
Settings → Secrets were loaded into the harness only at startup, so a key added later never reached `shell_execute`. Agents then tried to source `$MEMORY/env` (blocked) and suggested pasting the key into chat or copying it into the repo.

- **Live:** shells, background tasks, agent subprocesses and MCP servers get the current Settings → Secrets as environment variables each time they start. Adding or rotating a key needs no restart.
- **Masked:** secret values in any tool result (and in routed grok / claude / opencode / codex output) are replaced with `[secret:NAME]` before they reach the transcript or the model. Agents can write scripts that use `$FOO_TOKEN` freely.
- **Guided:** the system prompt and tool descriptions say to use `"$NAME"`. Sourcing `$MEMORY/env` is still blocked, and the error now lists the available names (never values).

### Earlier — v0.4.18

Highlights since **[v0.4.17](https://github.com/rendicott/marble/releases/tag/v0.4.17)** (schema **v12**, additive). Pairs with **[marble-desktop-peer v0.2.3](https://github.com/rendicott/marble-desktop-peer/releases/tag/v0.2.3)**.

### Machines can enroll themselves ([ADR-0036](adr/0036-peer-enrollment-grants.md))
Pairing a peer used to need an operator at both ends: carry an H-code over, type the P-code back, click Confirm. That blocks disposable VMs and fleet provisioning. Now **Settings → Computers → Create grant** mints a single-use secret for a machine you are about to bring up. Deliver it however fits (cloud-init / user-data, SSH, a file drop) and the machine enrolls with one request:

```bash
MARBLE_HARNESS=http://harness:8080 MARBLE_GRANT=mgrant_… marble-peer enroll   # peer v0.2.3+
```

- Grants are single use and expire after 24h by default (up to 7 days). Only a hash of the secret is stored.
- The machine's own hostname becomes its computer id; the name you gave the grant is only a hint.
- Optional source-address allowlist per grant; failed claims are rate-limited per address.
- `/api/computers/enroll` is off (404) unless a grant is pending.
- Pending grants show on the Computers page as *expected, waiting for it to call home*, so a provisioning that never arrives is visible. Claimed grants show who claimed them, from where and with which peer version.
- A peer that lost its credentials can re-enroll with a fresh grant and keeps its computer id.

The H-code / P-code flow is unchanged for interactive pairing. API and a provisioning recipe: [docs/peer-protocol.md](docs/peer-protocol.md#enrollment-grants-adr-0036).

### Earlier — v0.4.17

Highlights since **[v0.4.16](https://github.com/rendicott/marble/releases/tag/v0.4.16)** (no schema change):

### See what a session is waiting on
When the agent schedules a continuation or starts a background task, the transcript now shows a live chip on that tool row, and a **Waiting on** bar above the message box lists everything still pending:

- **Continuations:** `⏱ next step · in 4m 12s` (or `when <task> finishes`), then `✓ fired 16:20`, `⏳ due, session busy, retrying`, `⚠ dropped: …` or `✕ cancelled`.
- **Background shell tasks:** `⚙ build <id> · running 2m 03s`, then the exit code and duration.
- **Background agents (grok / claude / opencode / codex):** `🤖 grok <id> · streaming_text 3m 15s`, flagged if a stuck hint fires.

Click a chip to copy its id; hover for the full prompt or command. Chips survive a page reload. After a harness restart they say the item is no longer tracked, since continuations and tasks live in memory.

### Also fixed
- A continuation that came due while its session was busy got one retry and was then silently dropped. It now keeps retrying for up to 30 minutes, and its chip shows what happened.
- `schedule_continuation` with `wait_for_task` set to a `call_agent_process` task id now fires when the agent finishes. Before, only shell background tasks were recognised and it waited for the 24-hour ceiling.

### Earlier — v0.4.16

Highlights since **[v0.4.15](https://github.com/rendicott/marble/releases/tag/v0.4.15)** (no schema change). Pairs with **[marble-desktop-peer v0.2.2](https://github.com/rendicott/marble-desktop-peer/releases/tag/v0.2.2)**.

### Zoom in on small targets
Desktop screenshots are downscaled to 1280 px, so a small pane (a phone mirror, a VM console, a dense table) left tap targets a few pixels wide and clicks missed. With peer v0.2.2:

- **`computer_screenshot(region: {x, y, w, h})`** returns that area at full detail. The coordinates are pixels of the image the agent is already looking at; `space: "screen"` takes display coordinates instead. A 400×500 region on a Retina Mac comes back at 800×1000. `scale` and `max_edge` (0 = uncapped) are also accepted.
- **Clicks follow the zoom.** After a region shot, click coordinates are pixels of the crop and the peer maps them back. Post-click screenshots stay zoomed, so each one confirms the hit at full detail; a screenshot without `region` zooms back out.
- **`computer_desktop_act(click, zoom: true)`** returns a native-detail crop centred on the click, to check it hit the intended control.
- **Precision is spelled out.** Screenshot results include a `precision` line, e.g. "image is 1.50× downscaled … for small targets re-shoot with region=…", and `meta` gains `region`, `zoom` and `downscaled`.

Older peers keep working; a region request to one returns an "upgrade marble-desktop-peer" error instead of a silently full screenshot.

### Earlier — v0.4.15

Highlights since **[v0.4.14](https://github.com/rendicott/marble/releases/tag/v0.4.14)** (no schema change):

### Quieter sessions locked to grok / claude / opencode / codex
A session locked to an agent preset used to check on the subprocess every second for the whole run, writing a new `subprocess streaming_text` line each time. After a couple of minutes those lines pushed the useful steps (routing, context) out of the turn view, and every tick re-scanned the working directory and process tree.

- The turn now waits for the subprocess to exit and shows the result the moment it does, with no polling.
- Status refreshes every 15 s as **one live line updated in place**: `subprocess · streaming_text · 3m15s · last signal session_state 2s ago`.
- A stuck hint, if one fires, gets its own line.

The session is still busy for the whole run, as before.

### Earlier — v0.4.14

Highlights since **[v0.4.13](https://github.com/rendicott/marble/releases/tag/v0.4.13)** (no schema change):

### The agent is told when it repeats itself
Long turns could burn ~190 tool calls re-reading the same memory topics, re-running the same shell command, or retrying a command the shell policy will always block, all silently, because every result looked like the first. The harness knows the call history, and now it says so:

- **Repeat notes.** Every tool+args combination is tracked across the whole turn, not just back-to-back. From the 3rd identical call with an identical result, the result carries `[marble] identical call #N this turn … result unchanged`. An identical *failure* is flagged from the 2nd attempt. If the result changed, nothing is added, so polling a file, URL or log is never flagged; agent and background-task polls by `task_id` are exempt.
- **Unchanged re-reads are stubbed.** For read-only tools (`memory_fetch`, `file_read`, `grep`, `web_fetch`, …) an identical result over 1 KB is replaced with a short "unchanged, N bytes omitted" stub, so a loop stops eating the context it needs to notice itself. The stub is only used when the earlier identical result is verifiably still in the prompt the model just saw; if it was trimmed away, the full result is sent again.
- **Repeat summary.** Each round's prompt lists the most-repeated unchanged calls.
- **Terminal blocks say so.** Shell-policy refusals now read "not retryable" and point to the alternative (e.g. `memory_*` tools for the memory directory).
- **Memory-path guard** also catches `~/…`, `$HOME/…`, `${HOME}/…` and quote-split forms. It remains best effort: a script that reads the path at runtime can't be seen from the command string.

### Earlier — v0.4.13

Highlights since **[v0.4.12](https://github.com/rendicott/marble/releases/tag/v0.4.12)** (no schema change):

### `stuck_hint` no longer kills agents that are thinking
`call_agent_process` used to flag a background agent as stuck when it had not written a file in cwd within `stuck_after_sec` of **starting**. Coding agents often reason for many minutes before their first edit, so healthy agents were reported stuck and killed mid-stream. `stuck_hint` now fires only when **every** liveness signal has been quiet for `stuck_after_sec` ([ADR-0035](adr/0035-subprocess-liveness-signals.md)):

- **Process tree** — I/O rate, CPU rate (real compute only) and child processes starting or exiting, across all descendants (tools that leave the agent's process group included). Sampled every 5 s in the background, so the verdict does not depend on poll cadence.
- **Output** — stdout/stderr growth.
- **cwd** — file changes, as before, now one signal of six.
- **Session state** — the CLI's own state files, found by a session id the harness pins at spawn (`-s` for grok, `--session-id` for claude). The flag and file globs are config (`session_id_flag`, `state_globs` per driver in `agent_process.json`), so when a CLI changes its layout it is a config edit; until then the other signals still decide.

Polls gain `progress.alive`, `alive_age_sec`, `alive_signal`, `last_signal_at`, `phase` and a per-signal `signals` map; `stuck_reason` names every signal measured and any that were unavailable. New config: `alive_window_sec` (120) and `liveness.{min_io_bytes_per_sec, min_cpu_percent, sample_sec}`. Existing config files inherit the defaults. `stuck_kill` still defaults to off.

### Earlier — v0.4.12

Highlights since **[v0.4.11](https://github.com/rendicott/marble/releases/tag/v0.4.11)** (no schema change):

### One peer, several harnesses (peer lock, protocol v2)
`marble-desktop-peer` can now be paired with **more than one harness at once**. It keeps a WebSocket to each, but **only the harness holding its lock may drive it** — two harnesses can no longer fight over the same mouse and keyboard.

- The peer advertises `caps.lock`; the harness acquires the lock on a session's first peer call and releases it when the **last** session on this harness finishes its turn. The lock is shared by all sessions, so sibling sessions don't shove each other out.
- A `lock_required` refusal is retried once (the previous holder ended cleanly).
- The lock survives a reconnect from the same harness process; a `hello_ack` with a new `instance_id` (harness restarted) drops a lock the dead process held.
- Clearing the lock from the peer tray stops the in-flight action and tells the holder it lost it.
- **Backwards compatible:** a v1 peer (no `caps.lock`) skips locking, and so does a v2 harness driving a v1 peer. See [`docs/peer-protocol.md`](docs/peer-protocol.md).

### Copy button on code blocks
Every fenced code block in the session log now carries a **Copy** button in its upper-right — dimmed until you hover or focus it, always visible on touch devices. It flashes **Copied** (or **Copy failed**) for a moment. Works in attachment markdown previews too, uses the async Clipboard API with an `execCommand` fallback, and the click never leaks into the bubble's own handlers.

### Also fixed
- Providers that reject `temperature` (newer Claude models answer HTTP 400 "temperature is deprecated for this model") no longer fail the turn: the harness retries once without it and remembers the omission for later calls.
- Embedded web assets are now served `Cache-Control: no-cache`. They carry no `Last-Modified`/`ETag`, so browsers were free to keep running a stale UI after an upgrade.

### Earlier — v0.4.11

Highlights since **[v0.4.10](https://github.com/rendicott/marble/releases/tag/v0.4.10)** (no schema change):

### Sessions survive restarts intact
- **Fixed:** reloading a session after a harness restart glued each **thinking** message onto the message before it and moved its id there — transcripts showed `## … · thinking` inside user/harness bubbles, and every later restart made it worse
- **Fixed:** after a reload, new messages could **reuse existing ids**, so the UI merged the wrong bubbles
- **Fixed:** attachment and screenshot **chips were lost on reload** (plain "screenshot.jpg" text, not clickable). Chips are now saved in the session file and restored; screenshot tool results rebuild theirs from `attachment_id`
- Reloaded sessions send **image references** to the model again (user uploads + screenshots), still capped by the per-request image limit
- Message text that looks like a heading or an HTML comment can no longer split a message or overwrite its id

### Repair existing sessions
Sessions saved by earlier versions may already be damaged. After upgrading, stop the harness and run:

```bash
marble-harness repair-sessions            # dry run: lists what it would fix
marble-harness repair-sessions -apply     # backs up $MEMORY/session, then rewrites
```

Use `-memory DIR` for a non-default data home. `-apply` refuses to run while a harness holds `marble.lock` (a running harness would overwrite the repair on its next save). It moves thinking ids back, renumbers duplicate ids, and restores chips from `session_attachments`; message text is unchanged. Safe to re-run.

### Earlier — v0.4.10

Highlights since **[v0.4.9](https://github.com/rendicott/marble/releases/tag/v0.4.9)** (schema **v11**: `model_catalog.max_images`; migration is idempotent):

### Per-request image limit (cheaper computer use)
- Every image in history (attachments, peer screenshots) used to be **re-sent on every model call** — long computer-use turns paid for stale screenshots again and again, and vLLM endpoints with `--limit-mm-per-prompt` failed the turn outright (`At most 2 image(s) may be provided in one prompt`)
- Sessions now send at most **2 images per request by default**: images from your latest message first, then the newest screenshots. Older ones stay in the transcript; the model gets a one-line placeholder telling it to re-screenshot if needed
- **Right-click / long-press 🔧** opens a new **Session settings** popover: type a number (1–100) or toggle **Max for model** (the catalog's cap, unlimited if none). `PATCH /api/sessions/{id}` accepts `image_limit` (number, `"model"`, or `"default"`)
- A harness note appears in the transcript the first time images are trimmed in a turn

### Learned provider limits
- New catalog field **`max_images`** (0 = unlimited/unknown) — Settings → Models, or `model_add` / `model_update`
- If a provider rejects a request for too many images, the harness reads the limit from the error, saves it to the catalog row, lowers the session setting if it was higher, and **retries the call** instead of interrupting the turn
- Nothing is hidden: a ⚠️ note lands in the transcript, the 🔧 popover updates live with "Set by the harness…", and a dot marks the wrench until you change the setting yourself

### Brand refresh
- Flat-glass **marble** mark, favicon + touch icons, and a lowercase wordmark

### Earlier — v0.4.9

Highlights since **[v0.4.8](https://github.com/rendicott/marble/releases/tag/v0.4.8)** (no schema change):

### Jump between final replies
- **▲ / ▼** at the left of the composer's action row (same row as attach + Send)
- **▲** jumps to the top of the last turn's final reply; press again for the one before
- **▼** walks forward, then to the bottom; grayed out when already at the bottom (▲ grays out at the first reply)
- Position-based, so it picks up from wherever you've scrolled manually

### Earlier — v0.4.8

Highlights since **[v0.4.7](https://github.com/rendicott/marble/releases/tag/v0.4.7)** (schema **v10**: `model_catalog.kind`; migration is idempotent):

### Generate images and SVG (ADR-0033)
- **`generate_image`** — text → image via an OpenAI-compatible **Images API** (`gpt-image-2.5-sunburst` / `flare`, `gpt-image-1-mini`)
- Writes into the **workspace** (`path`, defaults to `generated/image-<ts>.png`) and stages durable **chat attachments** so the image shows up inline
- Args: `prompt`, `path`, `model_id`, `size`, `quality` (`low`…`max`), `background` (**`transparent`** by default — logos), `output_format`, `n`, `vectorize`, `attach`
- **`vectorize: true`** traces the raster to a **real SVG** via [`vtracer`](https://pypi.org/project/vtracer/) (`pip install vtracer`); degrades to a note if absent
- Reports token `usage` and an estimated `est_cost_usd`; capped at **6 calls per turn**
- Image models are catalog rows with **`kind=image`** — they are **never** session models (selecting one is rejected) and no longer 404 on `/chat/completions`

### Local model reasoning
- `chat_template_kwargs` (Qwen `enable_thinking`) is sent **only to Qwen** models; Mistral rejected it with HTTP 400
- Mistral reasoning effort is binary: `low`/`medium` map to **`high`**

### Earlier — v0.4.7

- **`computer_exec`** tool, type-class escalate lock, clearer `shell_execute` host reporting

### Earlier — v0.4.6

Highlights since **[v0.4.5](https://github.com/rendicott/marble/releases/tag/v0.4.5)** (no schema change):

### mpub images, verification, and working URLs
- **`assets`** on `mpub_publish` — workspace images (png/jpg/gif/webp/avif/svg) served at `/mpub/{slug}/{file}` with the page's visibility; reference by bare file name in HTML or markdown (`![alt](shot.png)`). No more base64 inlining.
- **`content_path`** publishes a workspace file as the body, sidestepping tool-call size limits.
- Publish/get report **`bytes`, `sha256`, `assets`**; publish adds **`warnings`** for relative refs with no matching asset and leftover `__PLACEHOLDER__`s.
- Returned **`url`** now uses `--public-url` / OAuth host / listen host instead of always loopback; `local_url` is added when it differs.
- Details: [mpub images and assets](#mpub-images-and-assets).

### Earlier — v0.4.5

Highlights since **[v0.4.4](https://github.com/rendicott/marble/releases/tag/v0.4.4)** (schema **v8–v9**):

### Selectable UI themes (ADR-0032)
- Settings ⚙ → **UI** — **dark** (default, today's look), **light**, and **tan** swatches
- Choice remembered in a `marble_theme` cookie (1 year, `SameSite=Lax`; `Secure` only on https)
- Applies immediately on click (Save not required); inline boot script avoids a flash of the wrong theme
- Chrome colors go through CSS tokens (`html[data-theme]`); web SPA only

### Subprocess context (ADR-0031) — schema v9
- `call_agent_process` and routed turns can inject a **pick-and-choose** context block (transcript, memory, files-read)
- Default **`full+memory`**; opt out with `context=none` / `[]`
- Per-call → per-session → preset/global; tool `session_set_subprocess_context`

### Agent-process presets (ADR-0030) — schema v8
- Settings → **Agents** catalog of grok/claude/opencode/codex CLIs with host detection
- Session **route** picker locks a session to a subprocess; right-click / long-press Send routes one turn
- Tools: `agent_preset_list` / `agent_preset_get` / `session_set_agent_preset`

### Secrets — `$MEMORY/env` is authoritative
- **Settings → Secrets** writes `$MEMORY/env` (mode 0600). That file now **wins** over process env for any name it contains, so edits apply live (~2s) with **no restart**.
- Process env (systemd `EnvironmentFile=` snapshot, shell `export`) is a **fallback** only for names *not* in the file.
- When a name is also set on the running process with a **different** (stale) value, the Secrets row shows an amber warning. Restart to clear the leftover process copy.
- **Delete caveat:** removing a name from the file still falls back to a leftover process-env value until restart. Updates are live; deletes need a restart to fully take effect.
- v0.4.3 documented “process env still wins”; that order is inverted here.

### Earlier — v0.4.4

Highlights since **[v0.4.3](https://github.com/rendicott/marble/releases/tag/v0.4.3)**:

### Turn sinks (ADR-0028)
- Mirror finished turns to **Orb**, Slack, ntfy, Discord, generic webhook, or stdout (`$MEMORY/sinks.json`)
- Settings → **Sinks** (list/editors/test) plus a per-session inherit/on/off popover
- **`manage_sinks`** agent tool — list/create/update/delete/test; session `set_override` / pause-all
- Orb sink sets `X-Orb-Return-Url` (deep link) and **`X-Orb-Run-Id`** = Marble session id so Orb clients can group turns
- Secrets by env-var **name** only (`secret_env`); example: [`adr/sinks.json.example`](adr/sinks.json.example)

### Attach images from URLs (ADR-0029)
- **`attach_from_url`** — HTTP(S) GET image URL(s) (png/jpeg/webp/gif; **no SVG**) → durable chat attachment
- Batch **max 4** URLs; 8 MiB cap; same SSRF policy as `web_fetch` (LAN allowed, cloud metadata blocked)
- Provenance in attachment **`meta_json`** (`source_url`, credit, license, …)
- **`POST /api/sessions/{id}/attachments/from_url`** for scripts/tests/non-agent clients
- Chip tooltip shows source/credit when present. Attaching is **not** a license clearance.

### Docs
- ADR-0028 accepted + implemented; ADR-0029 accepted + implemented (M1)

### Earlier — v0.4.3

Highlights since **[v0.4.2](https://github.com/rendicott/marble/releases/tag/v0.4.2)**:

### Server-side TTS (ADR-0027)
- Optional neural narration (`$MEMORY/tts.json` + `ELEVENLABS_API_KEY` / OpenAI-compatible TTS)
- `GET /api/tts/status`, `POST /api/sessions/{id}/tts`; audio stored as session attachments (inline GET)
- Off by default; see [`adr/tts.json.example`](adr/tts.json.example)

### Secrets UI
- **Settings → Secrets** edits `$MEMORY/env` (mode 0600) live — catalog `api_key_env` names, no restart
- Process env still wins (inverted later; see **v0.4.5**); systemd example uses `EnvironmentFile=-%h/.marble/env` (dropped `~/.config/marble/env`)

### Computer use
- Harness **Accept/Deny confirm page** (`/confirm/{id}`) plus live session card for `computer_confirm`
- Peer screenshots staged as chat image attachments so vision models actually see pixels
- **SVG** allowed as a **document** chip (download / source preview; never served as `image/svg+xml`)
- Process default **`CapImages=true`** so screenshots reach the model unless a catalog row sets `cap_images=0`

### Reliability
- **Deadlock fix:** `advisory()` no longer re-locks the session mutex (non-vision model + `computer_screenshot` wedged `/api/sessions` and `/api/health`)
- `List` / `DirtyCount` / `Daemon.Health` no longer hold a global lock across per-session mutexes
- `/api/health` model ping capped at **5s**
- `call_agent_process` progress: cwd mtime / stuck hint instead of identical poll JSON

### Transcript density (ADR-0026)
- Compact tool rows by default (expand on demand), timestamps, thinking status

### Docs
- ADR HTML kit (`*-doc.html`, `adr/index.html`, `render_docs.py` / `serve.py`)
- ADR-0026 accepted; ADR-0027 accepted

### Earlier — v0.4.2

Highlights since **[v0.4.1](https://github.com/rendicott/marble/releases/tag/v0.4.1)**:

### Models & API keys
- **`model_add` / `model_update` / `model_get`** agent tools — catalog writes store **env var names** only (`api_key_env`)
- Live re-read of **`$MEMORY/env`** so new catalog keys work without restart (Settings → Secrets)
- Settings chips: **key ok / key missing** for process + catalog models

### Gemini / provider tooling
- Preserve tool-call **`extra_content`** (e.g. Gemini `thought_signature`) across rounds
- Sanitize tool history (orphan calls / empty function names) for stricter OpenAI-compatible providers

### Wonderstand protocol (ADR-0024 / ADR-0025)
- Optional **`client` advertise** on create/postMessage; sticky session client (in-memory)
- Optional assistant **`presentation`** field (phases, `speech_text`, visuals); MD dual-write + fence extract + size caps
- Wonderstand **prompt pack** when `client.name=wonderstand` && `protocol≥1`

### Docs
- ADR-0024 pointer, ADR-0025 protocol (accepted)
- Payload sketch: [`docs/wonderstand-protocol-sketch.md`](docs/wonderstand-protocol-sketch.md)

### Earlier — v0.4.1

Highlights since **[v0.4.0](https://github.com/rendicott/marble/releases/tag/v0.4.0)** (schema **v5–v7**):

### Remote computer use — marble-peer (ADR-0020 / ADR-0021) — schema v5
- **Harness-side pairing hub** (`internal/peerhub`) + SQLite **computers** registry and session bind (`computer_id`)
- **Settings → Computers** — register/list peers, online status, session bind
- **Agent tools** — `computer_list` / `computer_bind` / `computer_screenshot` / `computer_desktop_act` / `computer_browser_*` (`ensure`, `tabs`, `open`, `snapshot`, `act` with `wait` / `set_input_files` / `click_text` / …) / `computer_confirm` / `computer_stop`
- Peer binary lives in a **separate repo**: **[marble-desktop-peer](https://github.com/rendicott/marble-desktop-peer)** (binary **`marble-peer`**, latest **[v0.1.0](https://github.com/rendicott/marble-desktop-peer/releases/tag/v0.1.0)**)
- Wire notes: [`docs/peer-protocol.md`](docs/peer-protocol.md)
- Screenshots land as **chat attachments** for vision models (ADR-0019)

### Long-turn efficiency (ADR-0022)
- Higher default loop budget for real computer-use work: **`--max-tool-iters` 200**, **`--tool-round-soft` 150**, **`--soft-wall` 20m**, **`--hard-wall` 2h**
- **Auto-continue** near the hard iter cap (`--auto-continue-reserve`, default 10) so turns end with a real assistant message + scheduled resume instead of a silent wall death
- **Anti-thrash rails** (configurable): sleep-only shell hard-block (`--block-sleep-shell`), stuck escalate after K consecutive `computer_*` failures (`--stuck-escalate-k`), eval-mutate budget (`--eval-mutate-max`); identical-tool anti-repeat **off by default** (`--anti-repeat-n 0`) after false positives on legitimate poll loops
- Outbound chat **normalize** after compact (avoids “system message must be at beginning” provider errors)
- Tool-result / screenshot discipline for long multi-tool turns

### Clerk — session attention dashboard (ADR-0023) — schema v6–v7
- **📋 Clerk** icon next to the Marble logo (desktop + mobile) → attention roster
- Idle sessions: process-model **summary**, **needs_user**, **action items** (heuristic fallback if the LLM fails)
- Working sessions: last **user** message snippet only (no LLM thrash summary)
- Sort: needs_user (longest idle) → idle → working; system agents excluded; closed hidden by default
- Continuous refresh on busy→idle; seed missing summaries on harness start; manual refresh (rate-limited)
- **Snooze** — 1h / 4h / 1d / tomorrow / 1w; hidden from main list until “Show snoozed”; **Wake** or send a message to clear (schema **v7** `snoozed_until`)

### Session UX
- **Titles** track the latest user message unless **renamed** (`title_custom`); rename from session menu
- Mobile layout polish (composer, overscroll, session chrome)
- Collapsed system-agents section in the sidebar

### v0.4.0

- **Selectable models (ADR-0018)** — schema v3 catalog, session picker, cron pin, Settings → Models
- **Multimodal attachments (ADR-0019)** — schema v4 stage/send, vision wire parts, chips + preview
- Loop / UI reliability (final assistant over SSE; Send locked while uploads in flight)

### Earlier

- **v0.3.0** — public hardening (mpub CSP, private 404, minimal public health, OAuth rate limits)
- **v0.2.0** — Google OAuth (ADR-0017), optional TLS, mpub visibility, GitHub Actions releases
- **v0.1.x** — durable cron (ADR-0015), `--api-key-env` (ADR-0016)

## Features

### Agent runtime
- **Multi-turn agent loop** — user message → model ↔ tools → final reply
- **Tool rounds** — soft advisory (default 150) / hard stop (default 200); near-cap **auto-continue**
- **Context budget** — trim history to the **active** model’s limits; soft warn, auto-compact via LLM system agent; outbound message normalize after compact
- **Soft / hard wall-clock** — advisory soft wall (default 20m) and hard turn deadline (default 2h)
- **Anti-thrash (ADR-0022)** — optional identical-call fail, sleep-only shell block, computer stuck-escalate, browser eval-mutate cap
- **Turn progress UI** — phase, iteration, tool rounds, context %, live steps, **Stop** to cancel
- **System agents** — e.g. compaction sessions in a separate sidebar section
- **Shell safety** — process-group kill on timeout/stop so backgrounded children cannot hang a turn

### Model providers
- **OpenAI-compatible** Chat Completions (`/v1/chat/completions`, `/v1/models`)
- **Process CLI model** — `--base-url`, `--model`, context flags, optional `--api-key-env` (always available as fallback)
- **Catalog models (ADR-0018)** — additional endpoints/models from Settings; per-entry base URL and `api_key_env`; session picker + cron pin
- **Local / open endpoints** — no API key by default (no `Authorization` header)
- **Optional API key auth (ADR-0016)** — `--api-key-env=NAME[,NAME2…]` (and catalog `api_key_env`) names only; first non-empty wins from **`$MEMORY/env`** (authoritative; Settings → Secrets; live re-read ~2s), then **process env** as fallback for names not in the file
- **Health / Settings** show auth mode, env name, **key ok / key missing** chips — never the secret
- **Multimodal (ADR-0019)** — image (+ basic document, including SVG as a downloadable document) parts; process default **`CapImages=true`** (catalog row can set `cap_images=0` for text-only endpoints)

### Auth & access (ADR-0017)
- **open** (default) — no login; local-operator trust model
- **google** — Sign in with Google when OAuth flags + allowlist are complete
- Allowlisted users are **full admins**; chat sessions are **shared**
- User identity on messages in UI/MD/events — **never** forwarded to the model
- Optional **HTTPS** via cert/key files, or TLS termination at a reverse proxy
- Login **rate limits** + capped pending OAuth state (DoS hardening)

### Tools
- **Filesystem** — `file_read` / `file_write`, `list_files`, `grep`, `glob`, `codebase_summary`
- **Edits** — `edit_file` (prior-read), `apply_patch` (atomic multi-hunk)
- **Shell** — `shell_execute` with deny-list policy, timeouts, output caps; optional `--disable-shell`
- **Background tasks** — `start_background_task` / `check_background_task` / `kill_background_task` for long-running shell jobs (use these for servers; prefer over `shell_execute … &`)
- **Continuations** — one-shot delayed resume (`schedule_continuation`: delay and/or wait for BG task); harness **auto-continue** near hard iter caps
- **Cron (ADR-0015)** — durable recurring schedules: `cron_list` / `cron_get` / `cron_create` / `cron_update` / `cron_delete` / `cron_run` (optional `model_id`)
- **Turn sinks (ADR-0028)** — mirror finished turns to Orb / Slack / ntfy / Discord / webhook / stdout (`$MEMORY/sinks.json`). Settings → Sinks plus `manage_sinks` (list/create/update/delete/test; per-session `set_override`). Secrets by env-var **name** only.
- **Agent presets (ADR-0030 / ADR-0031)** — Settings → Agents catalog of grok/claude/opencode/codex CLIs with host detection; session **route** picker locks a session to a subprocess; right-click/long-press Send routes one turn. Subprocess **context** defaults to `full+memory` (opt out with `context=none`). Tools: `agent_preset_list` / `agent_preset_get` / `session_set_agent_preset` / `session_set_subprocess_context`.
- **Models (ADR-0018 / ADR-0033)** — `model_list` / `model_get` / **`model_add`** / **`model_update`** / `session_set_model` (catalog writes store env **names** only; agent can research base_url & limits via web tools). Rows carry **`kind`**: `chat` (default) or **`image`** for Images-API models called through **`generate_image`**. Settings → Models **Default** checkbox stores the catalog model new sessions start on (`settings.default_model_id`); an unavailable choice falls back to the harness launch model
- **Computer use (ADR-0020)** — `computer_*` tools against a paired **[marble-peer](https://github.com/rendicott/marble-desktop-peer)** (browser CDP + desktop + confirm). Confirm cards in the session UI and a Tailscale-reachable `/confirm/{id}` page.
- **Web** — `web_fetch` (HTTP(S) → markdown/JSON); prefer after MCP search when available; image URLs go through `attach_from_url`
- **External agents (ADR-0014)** — `call_agent_process` (`format=grok|claude|opencode|codex`) with optional `workdir`, high timeouts, `background` mode
- **Memory & skills** — `memory_*` under `$MEMORY/knowledge/`, `skill_*` from skill roots; prompt nudges memory when unsure
- **Context** — `get_context_usage`, `session_compact`
- **Attachments** — `message_attach` (workspace path → durable chip); **`attach_from_url`** (HTTP image URL → chip + `meta_json` provenance, ADR-0029); **`generate_image`** (prompt → workspace PNG/JPEG/WebP + chip, optional SVG trace, ADR-0033); `attach_file` (ephemeral workspace preview)
- **MCP** — optional stdio/HTTP servers from `$MEMORY/mcp.json` (e.g. Tavily web search)
- **Server-side TTS (ADR-0027)** — optional `$MEMORY/tts.json` + `ELEVENLABS_API_KEY`; `GET /api/tts/status`, `POST /api/sessions/{id}/tts`; audio as session attachments (inline GET). Off by default.
- **mpub** — publish HTML/markdown at `/mpub/{slug}`; tools: `mpub_publish` / `list` / `get` / `unpublish` / `mpub_set_visibility`

### Sessions & memory
- **Multi-session** web UI with short session ids
- **Deep links** — `/s/{session_id}` restores a session in the UI
- **Titles** — auto from last user message unless operator **renames** (`title_custom`)
- **Markdown-first** transcripts under `$MEMORY/session/<id>.md` (including attachment sentinels)
- **SQLite dual-write** (`marble.db`) for index, events, settings, cron, **model catalog**, **attachments**, **computers**, **clerk**, daemon state
- **Schema** — binary supports **v13** (v3 catalog · v4 attachments · v5 computers · v6 clerk · v7 clerk snooze · v8 agent presets · v9 subprocess context · v10 model kind · v11 max images · v12 computer grants · v13 session project directory); stepwise migrate on open
- **Limp mode** if the DB schema is unreadable/mismatched (chat + MD still work)
- **Daemon** — periodic flush, prune closed sessions, blob/attachment GC, daily compaction
- **Session info** panel — tokens, tool histogram, recent events
- **Every-turn soul (ADR-0013)** — optional `$MEMORY/soul.md`, read fresh each turn: a second system message on Marble-model user sessions, and a prepended block on preset-routed turns
- **Cron session badges** — 🕐 next to sessions bound to durable cron jobs
- **Per-session model_id** — catalog override until cleared back to process default
- **Per-session computer_id** — bind a [marble-peer](https://github.com/rendicott/marble-desktop-peer) for `computer_*` tools

### Web UI
- Chat with **markdown** rendering (user + assistant)
- Left session list + system agents, **Close**, **Session info**, **Rename**
- **Clerk (📋)** — attention dashboard: summaries, needs-you, snooze, jump-to-session
- **Session model picker** — switch catalog model for the next turn
- **Composer attachments** — paste / drop / paperclip; stage chips; Send waits for uploads
- **Workspace explorer** modal (browse/edit/upload under the tool jail)
- **System prompt & soul** modal (👁) — immutable system prompt + editable soul
- **Cron jobs** modal (🕐) — list/create/edit/enable/run-now/history + next-fire preview + optional model pin
- **Settings** modal (⚙) — runtime (CLI model + OAuth), **Models** catalog, **Agents** presets (ADR-0030), **Secrets** (`$MEMORY/env`; file authoritative), **Computers** ([marble-peer](https://github.com/rendicott/marble-desktop-peer) pairing), DB settings, MCP, **UI** prefs + **themes** (ADR-0032: dark / light / tan, cookie)
- **Compact tools** (ADR-0026) — tool rows collapsed by default; timestamps on user/assistant/tool
- **Mobile-first** polish for composer, panels, and session chrome
- SSE live updates for messages, tools, turn progress, attachments, peer confirms
- Sign-in flow when Google mode is enabled

### Cron jobs (ADR-0015)
- **Durable** SQLite schedules (survive restart); **not** a replacement for one-shot `schedule_continuation`
- Schedule kinds: **5-field cron** and **interval** (min 60 seconds)
- On fire: inject `[cron:id name]` + prompt into a target session and start a turn
- Optional **model_id** pin (ADR-0018) for the cron turn’s effective model
- Missing session → **create** a new session and rebind the job; busy → **skip**; limp/model-down → pause fires
- Caps: 50 jobs, 3 concurrent cron turns; run history pruned (last 50/job and/or 30 days)
- Same store for UI and agent tools

### mpub visibility
| Visibility | Who can read `/mpub/{slug}` |
|------------|----------------------------|
| **private** (default for new publishes) | Allowlisted admins when Google auth is on; everyone in open mode |
| **public** | Anyone (no login) |
| Legacy docs (no `visibility` field) | Treated as **public** (old links keep working) |

Agents should leave new pages **private** unless the user **explicitly** asks to make a page public. Use `mpub_set_visibility` to promote/demote without rewriting the body.

Anonymous requests for private or missing slugs both return **404** (no existence leak). All mpub responses send a strict **CSP** that disables scripts (mitigates same-origin XSS if public HTML is ever published).

### mpub images and assets
`mpub_publish` takes `assets` — workspace image paths (png/jpg/gif/webp/avif/svg, ≤10 MiB each, ≤50 per page, names `[A-Za-z0-9._-]`). They are stored in `$MEMORY/mpub/{slug}/assets/` and served at `/mpub/{slug}/{file}` with the same visibility as the page. Reference them by bare file name (`<img src="shot.png">` or `![alt](shot.png)`); relative refs that match an asset are rewritten at serve time. Assets add/replace by name and survive text-only republishes.

`content_path` publishes a workspace file as the body (avoids tool-call size limits). The publish result reports `bytes`, `sha256`, stored `assets`, `warnings` (relative refs with no matching asset, leftover `__PLACEHOLDER__`s), and a `url` built from `--public-url` (falling back to the listen address) with `local_url` for loopback. `mpub_get` returns the same `sha256`/`assets` for verification.

## Launch

### 1. Prerequisites
- Go 1.22+ (module and release builds target Go 1.22)
- A running **OpenAI-compatible** chat API (`/v1/chat/completions`, `/v1/models`) — local (no key) or hosted (API key via env)
- Optional: Node/`npx` if you use stdio MCP servers (e.g. Tavily)
- Optional: `grok` / `claude` / `opencode` / `codex` CLIs on `PATH` for `call_agent_process`

### 2. Build

```bash
git clone https://github.com/rendicott/marble.git
cd marble
go build -o bin/marble-harness ./cmd/marble-harness
```

### 3. Run (foreground)

**Local / open model (no API key):**

```bash
./bin/marble-harness \
  --workspace /path/to/workspace \
  --memory ~/.marble \
  --base-url http://127.0.0.1:8000/v1 \
  --model YourLocalModelId \
  --addr :8080
```

**Hosted provider (API key from environment — ADR-0016):**

```bash
# Never put the secret on the CLI. Name the env var instead:
export OPENAI_API_KEY=sk-...   # placeholder — use your real key only in the environment
./bin/marble-harness \
  --workspace /path/to/workspace \
  --memory ~/.marble \
  --base-url https://api.openai.com/v1 \
  --model gpt-4.1-mini \
  --api-key-env=OPENAI_API_KEY \
  --addr :8080
```

**xAI Grok example:**

```bash
export GROK_API_KEY=...        # or XAI_API_KEY — match --api-key-env
./bin/marble-harness \
  --workspace /path/to/workspace \
  --memory ~/.marble \
  --base-url https://api.x.ai/v1 \
  --model grok-4.5 \
  --api-key-env=GROK_API_KEY \
  --context-limit 500000 \
  --max-output 32768 \
  --context-reserve 8192 \
  --addr :8080
```

- `--api-key-env` accepts a **comma-separated** list; the first non-empty env wins (e.g. `OPENAI_API_KEY,OPENROUTER_API_KEY`).
- If the flag is omitted or the env is empty, Marble sends **no** `Authorization` header (local default).
- There is no `--api-key=sk-…` flag (avoids argv / process-list leaks).

Open **http://127.0.0.1:8080/** (or `http://host:8080/s/{session_id}` for a deep link).

| Flag | Meaning | Typical default |
|------|---------|-----------------|
| `--workspace` | Tool jail (files + shell cwd root) | `.` |
| `--memory` | Session MD, DB, MCP config, mpub, soul, cron | `~/.marble` |
| `--base-url` | OpenAI-compatible API root | `http://127.0.0.1:8000/v1` |
| `--model` | Process default model id (catalog can add more) | set explicitly for your stack |
| `--api-key-env` | Env var name(s) for process model API key (optional) | empty = no auth |
| `--oauth-client-id` | Google OAuth client ID | empty = open mode |
| `--oauth-client-secret-env` | Env var name for OAuth client secret | — |
| `--oauth-redirect-url` | Public OAuth callback URL | — |
| `--oauth-allow-emails` | Comma-separated allowlist | — |
| `--oauth-allow-file` | Allowlist file path | — |
| `--tls-cert-file` / `--tls-key-file` | Optional HTTPS PEM paths | empty = HTTP |
| `--context-limit` | Model context window (tokens) | `262144` |
| `--max-output` | Max generation tokens per model call | `32768` |
| `--context-reserve` | Reserved for tools/formatting | `8192` |
| `--max-tool-iters` | Hard max model↔tool rounds per user turn | `200` |
| `--tool-round-soft` | Soft advisory tool-round threshold | `150` |
| `--soft-wall` / `--hard-wall` | Soft advisory / hard turn deadline | `20m` / `2h` |
| `--auto-continue-reserve` | Auto-continue when remaining iters ≤ N (`0` = off) | `10` |
| `--anti-repeat-n` | Fail after N identical tool fingerprints (`0` = off) | `0` |
| `--block-sleep-shell` | Reject pure sleep/timeout `shell_execute` | `true` |
| `--stuck-escalate-k` | Escalate after K consecutive `computer_*` failures | `3` |
| `--eval-mutate-max` | Cap mutate browser evals in recent window | `5` |
| `--addr` | UI / API listen address | `:8080` |

Full list: `./bin/marble-harness -h`

### 4. Recommended: user systemd service

Marble is designed so **one process owns** `$MEMORY` (file lock). Prefer a **user** unit over ad-hoc background shells.

Example unit (`~/.config/systemd/user/marble-harness.service`):

```ini
[Unit]
Description=Marble agent harness
After=network-online.target

[Service]
Type=simple
WorkingDirectory=%h
# Optional: seed process env at start for consumers that read os.Getenv
# directly (OAuth client secret, etc.). Settings → Secrets writes this same
# path; the harness treats the file as authoritative for ResolveAPIKeyEnv
# (model/sink/TTS/MCP keys) and re-reads it live — no restart for updates.
EnvironmentFile=-%h/.marble/env
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin
ExecStart=%h/src/marble/bin/marble-harness \
  --workspace %h \
  --memory %h/.marble \
  --base-url http://127.0.0.1:8000/v1 \
  --model YourLocalModelId \
  --addr :8080
# For a keyed cloud provider, also pass e.g.:
#   --api-key-env=OPENAI_API_KEY
#   --base-url https://api.openai.com/v1 --model ...
Restart=on-failure
RestartSec=3
KillMode=control-group

[Install]
WantedBy=default.target
```

```bash
# If using a cloud key (or use Settings → Secrets in the UI):
umask 077
printf 'OPENAI_API_KEY=sk-...\n' > ~/.marble/env
chmod 600 ~/.marble/env
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now marble-harness
systemctl --user status marble-harness
journalctl --user -u marble-harness -f
```

After code or UI changes (static assets are **embedded** at build time):

```bash
go build -o bin/marble-harness ./cmd/marble-harness
systemctl --user restart marble-harness
```

Put secrets (e.g. `TAVILY_API_KEY`, `GROK_API_KEY`) in **`$MEMORY/env`** (Settings → Secrets). That file is authoritative for names it contains; process env is fallback only. **Not** in the unit `ExecStart` line, and **never** in git.

### 5. Google OAuth + multi-user (ADR-0017)

Default remains **open** (no login). Google mode turns on only when all of these are set:

```bash
export GOOGLE_OAUTH_CLIENT_SECRET=...   # never put secret on the CLI

./bin/marble-harness \
  ... \
  --addr :8080 \
  --oauth-client-id=YOUR_ID.apps.googleusercontent.com \
  --oauth-client-secret-env=GOOGLE_OAUTH_CLIENT_SECRET \
  --oauth-redirect-url=https://your-public-host:8080/auth/callback \
  --oauth-allow-emails=you@example.com,friend@example.com \
  --oauth-allow-file=/home/you/.config/marble/allowlist.txt
```

- All allowlisted users are **full admins**; sessions are **shared**.
- User identity is stored on chat messages (UI/MD) but **not** sent to the model.
- **`GET /api/health`** is public but **minimal** when unauthenticated in Google mode (`ok`, `auth_mode`, `tls_enabled` only). Full health after login.
- **mpub**: *public* pages stay open (with CSP); *private* pages are admin-only (anonymous → **404**).

**OAuth redirect URL:** there is no separate OAuth port. The callback is on the **same HTTP listener** as the UI (`--addr`, default `:8080`), path **`/auth/callback`**. Register that full URL in Google Cloud Console (Authorized redirect URIs), and pass the same value as `--oauth-redirect-url`.

| Setup | Example `--oauth-redirect-url` |
|-------|--------------------------------|
| Local HTTP | `http://127.0.0.1:8080/auth/callback` |
| Public host + Marble TLS | `https://your-host:443/auth/callback` (or your public port) |
| Behind Caddy / ALB / Tailscale Serve | `https://your-public-hostname/auth/callback` |

### Public VPS checklist

When exposing Marble on a public IP (e.g. **:443** + TLS + OAuth):

1. Use **complete** Google OAuth flags (never leave **open** mode on the public address).
2. Keep the allowlist **tiny**; enable 2FA on those Google accounts.
3. Prefer a dedicated OS user and a **narrow** `--workspace` (not `$HOME` / `/`).
4. Consider **`--disable-shell`** if shell is not required.
5. Audit `$MEMORY/mpub` before go-live: demote secrets to **private**; legacy docs without `visibility` are treated as **public**.
6. Prefer not publishing **public HTML** with active content; CSP blocks scripts but treat public pages as hostile.
7. Firewall: only 443 (and SSH from your IP if needed).

### 6. Optional TLS (ADR-0017)

```bash
--tls-cert-file=/path/to/fullchain.pem \
--tls-key-file=/path/to/privkey.pem
```

Omit both for plain HTTP. Behind Caddy/ALB/Tailscale Serve you can leave TLS off on Marble and terminate HTTPS at the proxy (`--oauth-redirect-url` still uses the public `https://` URL). Automatic Let's Encrypt is not in-process yet.

### 7. Optional MCP

```bash
cp adr/mcp.json.example ~/.marble/mcp.json
# edit servers; set env vars for keys, then restart Marble
```

Tools show up as `mcp_<server>_<tool>`.

### 8. Optional external agents

```bash
cp adr/agent_process.json.example ~/.marble/agent_process.json
# enable the desired drivers; ensure binaries on PATH
```

### 9. Optional remote computer use (marble-peer)

Desktop hands/eyes for `computer_*` tools ship as a **separate binary**, not in this monorepo:

| | |
|--|--|
| **Repo** | [github.com/rendicott/marble-desktop-peer](https://github.com/rendicott/marble-desktop-peer) |
| **Binary** | `marble-peer` |
| **Releases** | [v0.1.0+](https://github.com/rendicott/marble-desktop-peer/releases) (same multi-arch GitHub Actions pattern as marble-harness) |
| **Data dir** | `~/.marble-peer` on the desktop machine |

```bash
# On the desktop (with a logged-in GUI seat + Chrome)
# Download from https://github.com/rendicott/marble-desktop-peer/releases
# or: go install / clone & build per peer README

# 1. In Marble UI: Settings → Computers → Pair → copy H-code
# 2. On the desktop:
marble-peer pair --harness http://127.0.0.1:8080 --code HXXXXX --allow-http
# 3. Confirm P-code in Marble Settings, then:
marble-peer run
# optional: marble-peer install-autostart   # Linux systemd --user + tray
```

Wire contract: [`docs/peer-protocol.md`](docs/peer-protocol.md). Peer install, Chrome mirror profile, tray, and keep-awake details: **[marble-desktop-peer README](https://github.com/rendicott/marble-desktop-peer#readme)**.

## Memory layout

```
~/.marble/                 # --memory leaf (may be outside workspace)
├── marble.db              # SQLite (WAL) — sessions, events, settings, cron_*, model_catalog,
│                          #   attachments, computers, clerk_session_state, daemon
├── marble.lock            # single-writer lock
├── memory-index.db        # memory_search FTS5 index (rebuildable cache; not exported)
├── session/<id>.md        # first-class transcripts
├── daily/YYYY-MM-DD.md
├── blobs/                 # large payload spill
├── attachments/           # staged/committed chat files (ADR-0019)
├── knowledge/             # memory_write target
├── skills/                # optional skills
├── mpub/<slug>/           # published pages
├── soul.md                # optional every-turn context (ADR-0013)
├── mcp.json               # optional MCP servers
├── tts.json               # optional server-side TTS (ADR-0027); see adr/tts.json.example
├── tts-cache/             # optional cross-session TTS audio cache
└── agent_process.json     # optional call_agent_process drivers (ADR-0014)
```

Operator secrets (API keys) live **outside** the repo and **outside SQLite**. Catalog models store only the **env var name** (`api_key_env`).

```
~/.marble/env              # $MEMORY/env — Settings → Secrets + live re-read (mode 0600)
```

Resolve order: **`$MEMORY/env`** (authoritative for names it contains), then **process env** (fallback). Settings → Secrets edits apply live (~2s). A leftover process copy (systemd `EnvironmentFile=` snapshot) is ignored while the file defines the name; restart to clear it. Deleting a name from the file still falls back to process env until restart.

Example after adding a Gemini catalog row with `api_key_env=GEMINI_API_KEY`:

```bash
umask 077
printf 'GEMINI_API_KEY=…\n' >> ~/.marble/env
# Or use Settings → Secrets in the UI.
# Catalog models pick this up within ~2s (no restart).
# Restart only to drop a stale process-env copy after a delete, or for
# consumers that still read os.Getenv at startup (e.g. OAuth client secret):
#   systemctl --user restart marble-harness
```

## State export/import

ADR-0039 Phase 1. `marble-harness state export` writes a `marble-state/v1` directory bundle. It snapshots `marble.db` with `VACUUM INTO` on a separate SQLite connection, so a running harness keeps `marble.lock`. Copied trees: `session/`, `daily/`, `knowledge/`, `skills/`, `mpub/`, `attachments/`, `blobs/`, `backups/`, plus `soul.md`, `mcp.json`, `tts.json`, `sinks.json`, and `agent_process.json`. Never copied: `tts-cache/`, `marble.lock`, `marble.db-wal`, `marble.db-shm`. `$MEMORY/env` is omitted unless `--secrets=age` encrypts it to `secrets.age`.

```bash
marble-harness state export -memory "$MEMORY" --stats
marble-harness state export -memory "$MEMORY" -out /path/bundle --secrets=age --age-recipient age1...
marble-harness state import -memory "$MEMORY" -in /path/bundle
marble-harness state import -memory "$MEMORY" -in /path/bundle -apply --rewrite-workspace /old=/new --age-identity /path/identity.txt
```

Export without `-out` only prints stats. Import without `-apply` verifies checksums and prints the plan. Import refuses a newer database schema than this binary, a checksum mismatch, a live `marble.lock`, and an existing destination `marble.db` (move it aside, or pass `--force-db`).

## MVP limitations

| Limitation | Notes |
|------------|--------|
| **Process model is CLI-only** | Change process `--model` / `--base-url` / key via restart; catalog entries are editable live in Settings |
| **No CLI multimodal flag** | Process default is `CapImages=true`; set catalog `cap_images=0` for text-only endpoints |
| **No inbound audio / PDF** | Outbound TTS narration is optional (ADR-0027). Chat attach is images + basic text/SVG documents; no PDF/mic |
| **Auth is allowlist, not multi-tenant** | Optional Google OAuth; all allowlisted users full admin / shared sessions — not per-user isolation or RBAC |
| **One harness per memory dir** | Second process fails on `marble.lock` |
| **Shell is powerful** | Deny-list policy, not a full sandbox; same OS user as the harness |
| **No token streaming** | Completions are request/response (progress UI covers loop phase, not token deltas) |
| **Stop is cooperative** | Cancels turn context; shell process-group kill best-effort |
| **Cron is session-bound** | Fires inject turns into sessions (create if missing); not OS crontab / shell-only jobs |
| **Login sessions are in-memory** | OAuth cookies lost on harness restart (re-login) |

## Architecture (short)

```
cmd/marble-harness/     # process entry
internal/
  config/               # CLI flags (API key, OAuth, TLS, loop walls / thrash)
  auth/                 # Google OAuth, sessions, middleware (ADR-0017)
  model/                # OpenAI-compatible client + multimodal content parts
  session/              # registry, agent loop, effective model, multimodal, daemon
  tools/                # tool implementations + catalog (incl. computer_*, thrash)
  peerhub/              # marble-peer WS / pairing hub (ADR-0020; peer binary separate)
  clerk/                # session attention dashboard (ADR-0023)
  cron/                 # durable scheduler (ADR-0015)
  mpub/                 # published pages + visibility
  agentproc/            # external agent drivers (ADR-0014)
  mcp/                  # MCP client
  memory/               # session markdown store, soul
  db/                   # SQLite dual-write (cron, catalog, attachments, computers, clerk)
  api/                  # HTTP JSON + SSE + models + attachments + mpub + cron + clerk + computers
  web/static/           # embedded SPA
  workspacefs/          # explorer FS API
adr/                    # architecture decision records
docs/                   # protocol notes (e.g. peer-protocol.md)
```

Design docs: [`adr/`](adr/) (HTML review pages + answers JSON for locked decisions).

Notable ADRs:

| ADR | Topic |
|-----|--------|
| 0012 | `web_fetch` |
| 0013 | System prompt viewer + soul |
| 0014 | `call_agent_process` |
| 0015 | Cron jobs (UI + tools) |
| 0016 | Optional model API key (`--api-key-env`) |
| 0017 | Google OAuth, multi-user identity, optional TLS |
| 0018 | Selectable models (catalog, per-session, cron pin) |
| 0019 | Multimodal attachments (images + basic documents) |
| 0020 | Marble Peer — remote computer use (harness contract) |
| 0021 | [marble-desktop-peer](https://github.com/rendicott/marble-desktop-peer) implementation (separate repo) |
| 0022 | Long-turn efficiency (anti-thrash, walls, auto-continue) |
| 0023 | Clerk — session attention dashboard (+ snooze) |
| 0027 | Server-side TTS |
| 0028 | Turn sinks (Orb / Slack / ntfy / Discord / webhook) |
| 0029 | Reliable image attachments (`attach_from_url`) |
| 0030 | Agent-process presets & turn send-routing |
| 0031 | Subprocess context injection (pick-and-choose) |
| 0032 | Selectable UI themes (dark / light / tan, cookie) |
| 0033 | Image-generation models (`kind=image`) + `generate_image` |
| 0034 | `computer_exec`, peer state legibility, type-class thrash guard |
| 0035 | Subprocess liveness signals (multi-signal stuck detection) |
| 0036 | Peer auto-enrollment via single-use grants |
| 0037 | Search sessions (magnifying glass, term index, schema v14) |
| 0038 | Context overage: clamp, typed retry, model-free rescue |
| 0039 | Harness state portability: export/import, warm standby |
| 0040 | Tool result continuation and edit normalization |
| 0041 | Async watch obligations (`watch` tool, `watch_jobs`, schema v15) |

## Releases

GitHub Actions builds **precompiled** binaries on version tags (`v*`). Latest tagged: **[v0.4.44](https://github.com/rendicott/marble/releases/tag/v0.4.44)**.

Desktop peer binaries are published from the peer repo: **[marble-desktop-peer releases](https://github.com/rendicott/marble-desktop-peer/releases)** (latest **[v0.2.2](https://github.com/rendicott/marble-desktop-peer/releases/tag/v0.2.2)** — region capture).

| Asset | Platform |
|-------|----------|
| `marble-harness-linux-amd64` | Linux x86_64 |
| `marble-harness-linux-arm64` | Linux aarch64 |
| `marble-harness-darwin-arm64` | macOS Apple Silicon |
| `Marble-Harness-<tag>-macOS-arm64.dmg` | macOS Apple Silicon, signed + notarized (only when Apple secrets are set) |

Also attached: `SHA256SUMS`.

### Signed macOS DMG

The Linux binaries are cross-compiled and unsigned. The macOS DMG is a separate job (`macos-dmg` in `.github/workflows/release.yml`) that runs on a GitHub-hosted macOS arm64 runner (`macos-15`, overridable via the repo variable `MACOS_RUNNER`). It signs `marble-harness` with a fixed identifier, `com.rendicott.marble-harness`, wraps it in a DMG, notarizes with `notarytool`, staples the ticket, and uploads the DMG onto the same release. A stable Developer ID is what keeps macOS Files-and-Folders grants alive across upgrades — an ad-hoc signature gets a new cdhash every build and macOS treats it as a different app, which is why the Downloads prompt returns after every bump.

The job checks for its secrets first and skips cleanly when any are missing, so a release still publishes the unsigned binaries. Add these under **Settings → Secrets and variables → Actions** (never commit them):

| Secret | What it is |
|--------|------------|
| `APPLE_CERTIFICATE_P12_BASE64` | Base64 of the Developer ID Application `.p12` (`base64 -i cert.p12`) |
| `APPLE_CERTIFICATE_PASSWORD` | Password for that `.p12` |
| `APPLE_SIGNING_IDENTITY` | Exact identity string, e.g. `Developer ID Application: Name (TEAMID)` |
| `APPLE_API_ISSUER` | App Store Connect API issuer ID (UUID) |
| `APPLE_API_KEY_ID` | App Store Connect API key ID |
| `APPLE_API_KEY_BASE64` | Base64 of the API key `.p8` |

The certificate must be **Developer ID Application**, not a development or distribution cert, and the API key needs the Developer role so `notarytool` can submit. Once the secrets are present, the next tag builds the DMG with no further changes.

```bash
# After downloading from https://github.com/rendicott/marble/releases
chmod +x marble-harness-linux-amd64
./marble-harness-linux-amd64 --version
./marble-harness-linux-amd64 \
  --workspace "$HOME" \
  --memory "$HOME/.marble" \
  --base-url http://127.0.0.1:8000/v1 \
  --model YourLocalModelId \
  --addr :8080
```

**Publish a release** (maintainers — **GitHub Actions only**; do not upload locally built binaries):

```bash
git tag v0.4.6
git push origin v0.4.6
# Workflow "Release" builds on ubuntu-latest, tests, and attaches assets
```

If a tag already exists but the workflow failed (e.g. GitHub outage), re-run from the Actions tab:

**Actions → Release → Run workflow** → enter tag (e.g. `v0.4.6`).

Workflow: [`.github/workflows/release.yml`](.github/workflows/release.yml).

## Tests

```bash
go test ./...
```

## License

See repository license if/when added; until then treat as source-available for personal/ops use unless otherwise stated.
