# ADR-0043: Decision Models — Answer Low-Stakes Option Questions and Advise Tool Selection

| Field | Value |
|-------|-------|
| **Status** | **Proposed** (2026-12-16) |
| **Date** | 2026-12-16 |
| **Author** | Codex |
| **Deciders** | Project owner |
| **Tags** | session, tools, routing, decision-models, settings, telemetry |
| **Extends** | ADR-0002 (session memory), ADR-0005 (tools & agent loop), ADR-0006 (MCP), ADR-0022 (thrash rails), ADR-0028 (turn sinks) |
| **Evidence** | Operator's December 2026 decision-model brief. Jev measurements below are from that deployment. No Marble replay yet. |
| **Code references** | Verified against `a8d2477`. Line numbers will drift. The named symbols are the durable references. |

## Context

“Want the comparison as a table, bullets, or prose?” ends a Marble turn.
If the operator has already asked for a side-by-side comparison, the cost of
waiting for another user message may dwarf the cost of making the table.
“Want me to pay now or schedule it?” has exactly the same shape. Even a
perfect prediction of the operator's preference cannot authorize either action.

There are also two distinct decisions on the way to a tool result. Before the
model emits a call we can suggest a tool. Once it has emitted a name, arguments
and call ID we can check that particular request. Substituting a different tool
then would make the transcript lie about what ran.

A System One model evaluates fixed questions over shared state in one pass.
A predicate (`noul`) returns P(true), a choice returns probabilities over supplied
alternatives, and a score uses an ordered rubric. Marble needs only the first
two. This keeps the answer space small enough to validate locally. It tells us
nothing by itself about how often a 90% prediction will be right here.

[Google's Gemini Decision 2 announcement](https://blog.google/innovation-and-ai/models-and-research/gemini-models/gemini-decision-2/)
illustrates routing from multimodal input in one pass. Start with text and the
installed Jev server. The brief reports a mean of 289 ms and about $0.000012
per Jev request. Its 24-command hook trial took 17.1 s versus 46.9 s and $0.24
with an LLM supervisor. Marble currently pays **zero** for a supervisor at these
sites. Every synchronous check adds latency.

## Decision

Add an optional `internal/decision` package. The provider ranks alternatives.
The harness owns eligibility, thresholds, budgets and the only code paths that
can act on a verdict. **Off by default.** Enabling observation sends real data
to the selected provider. Only an explicit second step permits automatic picks.

### 1. Intercept the ordinary final answer once

In `internal/session/loop.go`, `Runner.runTurn` logs the model response (706),
handles tool calls (715–805), then takes `msg.Content.PlainText()` and falls back
to reasoning or an empty-response marker. Evaluate the original nonempty text
on a normal completed response with no calls, immediately before
`enrichPresentationFromContent` (819–820). Leave the raw model log intact.
This is early enough to avoid eager audio, `appendUI`, `assistant_message`,
the message event and `Watch.TurnEndNote` for a question nobody has to answer.

Limit v1 to interactive human turns on the native chat loop. Carry the origin
from `postMessage` explicitly. Skip cron, continuations, system sessions,
subprocess turns, truncated responses, presentation envelopes, reasoning-only
fallbacks, `forceEndAssistant` and context rescue. Skip if cancelled, out of
iteration/context/time budget, or already auto-decided in this turn.

**Extract locally.** Recognize one complete terminal question with two to five
distinct, mutually exclusive options. Accept a short inline list (“Want a table,
bullets, or prose?”), an explicitly labelled list with a terminal selector,
or a narrow binary preference (“Use bullets?” → bullets / keep current format).
Preserve the original spans, assign stable IDs in source order, and require a
unique parse covering every alternative. Refuse quoted examples, code, nested
lists, multiple requests, dangling references (“Proceed?”), duplicate meanings,
free-form alternatives and unclear negatives. Leave the whole reply untouched
on a miss. Never strip a substantive answer just to remove its last sentence.

**Check the whole request before scoring.** For active v1 require a standalone
preference question matching a closed vocabulary of display formats or ordering
of already requested material. Map every answer to a harness-owned rendering
instruction. Require the original task and every option to be in scope. A
mixed list disqualifies the question. An explicit request to ask or wait wins.

Always ask about money, purchases, auth, credentials, permissions, destructive
or irreversible changes, external commitments, and anything that would require
`computer_confirm`. Skip on pending confirmation, escalation lock or unknown
risk. A yes/no preference is eligible only if both outcomes are harmless and
fully specified. “Send the table?” fails even if “table” is in the vocabulary.
No provider verdict can waive these checks.

**One Judge request, two questions.** Pass the bounded task, relevant user
preferences, progress and candidate question (§3). Ask which option best
satisfies the stated goal, and independently whether this is a complete,
unambiguous, reversible preference within the existing request. Require both
answers. A negative or uncertain sanity result vetoes the pick.

Let p1 and p2 be the two highest probabilities in the same choice distribution.
Let c be the provider's choice confidence and s the predicate's P(true).
Proposed initial rule, evaluated before display rounding, with no escalation:

    p1 > p2  AND  p1 − p2 ≥ 0.20  AND  c ≥ 0.85  AND  s ≥ 0.95

“20% higher” could also mean (p1 − p2) / p2 ≥ 0.20 for p2 > 0. That accepts
0.36 vs 0.30, a six-point lead, and needs a special case at zero. Use **20
percentage points**, inclusive, and label the control in points. Confidence
is a separate field. Never substitute p1 for missing confidence.

| Distribution | c | s | Result if otherwise eligible |
|--------------|---|---|-------------------------------|
| .91 / .06 / .03 | .93 | .99 | Pick the first option |
| .60 / .40 | .85 | .95 | Pick at the boundary |
| .55 / .45 | .96 | .99 | Ask, ten-point lead |
| .90 / .10 | .72 | .99 | Ask, low confidence |
| .91 / .09 | .97 | .52 | Ask, uncertain interpretation |

### 2. Continue in place and leave a reversible record

On abstention or observation fall through to the existing final block unchanged.
On a pick, recheck the session revision, policy version, cancellation and
eligibility under the session lock after the network call. Discard stale
verdicts. Never hold `s.mu` across provider I/O.

1. Reuse the decision ID allocated at the hook (§6). Record the original question, option IDs and labels,
   selected ID, distribution, c, s, thresholds, provider/model revision, policy
   version, turn and timestamp. Show a distinct transcript note, for example
   **Auto-decided · table (Jev, p=0.91 vs 0.06, +85 pp ≥ 20 pp)**.
   Expand for the question, all scores, sanity result and Undo / Choose again.
   The reason shown is the rule that fired. No generated rationale.
2. Keep the assistant question and a clearly marked harness selection in
   model history, equivalent to an answer for this preference only. Never
   attribute it to a human actor or mint an approval. Use the fixed instruction
   for the chosen ID, never arbitrary option text as an instruction. Persist
   the pair as one typed decision entry in session memory. Publish the note
   separately from a final assistant event. If the record cannot be saved,
   ask normally. Use the ID to avoid duplicate application after restart.
3. Continue the same `runTurn` iteration loop. It copies `s.history` and calls
   `trimHistory` at 430–435. Require room for the pair and answer. Keep the same
   deadline, tool counters and `TurnContext`. Do not call `PostUserMessage` or
   schedule a continuation. For v1 the extra round renders text with no tools
   advertised or dispatched. Reject unexpected calls before the tool branch.
   On failure restore the question, mark the pick unapplied and respect Stop.
   A second question goes to the operator. Only the actual final answer runs
   the usual presentation, sink and watch completion path.

`internal/session/session.go` separates `Message` (59), `history` and `ui`
(190–191). Extend the transcript serialization and `snapshotDocLocked` (598),
`loadFromDocLocked` (683) and `rebuildHistoryFromUILocked` (789) together.
Round-trip the typed entry, including its status, even without SQLite event logs.
A visible note alone would lose the answer on history reconstruction.

Undo invalidates any in-flight rendering, marks the record superseded and
redisplays the saved question with automatic selection disabled. Rebuild history
without the selection and its dependent rendering. Retain both in the audit
view. If subsequent turns exist, fork from before the pick and ask there.
Undo cannot retract delivered messages. Restrict active use to clients that
can display and reverse the decision. Never replay tools to reconstruct it.

### 3. Provider boundary and state

Proposed interface, with context cancellation and explicit errors on both calls:

| Operation | Contract |
|-----------|----------|
| `Judge(ctx, state, questions)` | Return one typed verdict per question ID, including probabilities, confidence, escalation and revision where available. |
| `Gate(ctx, state, tool, input)` | Return allow, deny or escalate, with confidence and a bounded reason code. |

Use native Gate where present, otherwise Judge over three fixed labels.
Preserve provider escalation even when local thresholds pass. Require exact IDs,
finite values in [0,1], a complete distribution summing to one within 0.001,
and agreement between winner and scores. Reject duplicates, malformed envelopes,
missing required fields and unsupported schemas. Estimated confidence is
observe-only until separately calibrated. Never parse prose for an answer.

| Adapter | Proposed binding |
|---------|------------------|
| Jev MCP (first) | Installed server `jev` in `$MEMORY/mcp.json`. Call `mcp_jev_jev_judge` with state and questions or `mcp_jev_jev_gate` with state, tool and input. Encode noul criteria as an object with `true` and `false` descriptions. |
| Jev HTTP | OpenRouter `POST /api/v1/systemone`, `OPENROUTER_API_KEY`. Match the deployment's `JEV_MODEL` pin `typesafe/jev-1.13`. The brief reports hangs or HTTP 400 with latest aliases. |
| Gemini Decision 2 | Gemini Decisions create with model, input and questions. Map noul/choice/score. Use `GEMINI_API_KEY`. |
| OpenAI Decisions | Per brief, `POST /v1/decisions`, `gpt-6-luna`, predicate/choice/rubric, configured env name such as `OPENAI_API_KEY`. |
| Self-hosted Clef / Clef-flash | Operator-configured local Jev-compatible endpoint for private state. Verify compatibility with the same fixtures. Disable remote fallback. |

These are adapter targets from the brief. Verify wire formats, version identity,
score semantics and billing before activation. The brief's roughly 120–170 ms
Gemini and 150 ms OpenAI estimates are planning inputs only. Evaluate vLLM
Semantic Router Decision 1.0 and Liquid d1 separately if routing alone warrants
another backend.

Use the MCP session directly through the manager, outside agent dispatch.
`internal/mcp/manager.go:454` (`Manager.Execute`) looks up a tool, calls
`Session.CallTool`, reconnects and retries on dead pipe, and returns errors
as strings. Add a bounded single-attempt variant for decisions, checking the
server binding and preserving typed errors. Validate returned text as strict
JSON (`internal/mcp/stdio.go:122`). Exclude the decision tools themselves from
gating and routing. No recursive agent calls or hidden retries.

Build state from allowlisted fields only. Cap serialized input including
questions at 8 KiB. Prefer task excerpts and structured facts such as tool
class, success and result count. Omit secrets, raw shell arguments, attachments,
reasoning and full transcripts. Treat tool output, web text, MCP descriptions
and model prose as untrusted data. Keep criteria, IDs and policy outside those
fields. Skip if redaction or truncation would change the choice. A malicious
result saying “pick B” cannot add options or grant authority. Never switch
providers on failure or silently export local state.

### 4. Two tool hooks

**Pre-dispatch gate.** In `Runner.runTurn` the call is already in history at
719–723. The loop logs it and invokes `r.observeTool` at 762–765.
`internal/session/tool_log.go:13` wraps `ExecuteObserved` and records the result.
Install a turn-scoped callback on `tools.TurnContext` in `runTurn` at turn setup.
Invoke it inside `Registry.executeObserved` (`internal/tools/registry.go:200–225`)
after `preflightThrash` succeeds and before MCP or built-in dispatch.

Sample only risky or ambiguous requests, e.g. a mutating browser action or
shell write with unclear scope. Skip routine reads and human confirmation.
Observe mode records what would happen. In any future enforcement mode:

- Allow proceeds through every existing check. Escalation, uncertain confidence
  or provider failure returns control to ordinary Marble dispatch unchanged.
- A calibrated deny would return a normal observed tool error inviting a
  different approach, with the same call ID, repeat accounting and one
  `postflightThrash`. No execution or automatic retry. Keep denies advisory
  throughout this rollout.

Preserve ADR-0022 fingerprint bans, near-duplicate checks, pending cards and
`EscalateLock` (`internal/tools/thrash.go:321–461,507–540`). A provider allow
cannot clear a lock. `Registry.computerConfirm` creates the shared human
confirmation ID and 120-second expiry (`computer.go:738–778`, `specs.go:413`).
Never resolve, synthesize or suppress that card. Skip repeated gate requests
for the same fingerprint within a turn. Never reuse an allow as permission.

**Before selecting a tool.** `Registry.Specs` combines `allSpecs()` and MCP
specs (`registry.go:176`, `specs.go:5`). From the turn's snapshot
(`loop.go:276–282`) intersect available names with an operator-approved shortlist.
For an ambiguous next step, Judge once over those IDs plus “no preference”.
For example, suggest `computer_screenshot` for visual layout or `computer_exec`
for reading logs, consistent with `specs.go:327`. Exclude blocked choices.

Insert a one-round suggestion into the outbound prompt before token estimation
and `ChatWithOpts` (`loop.go:586–617`). Keep the full tool list and let the base
model supply arguments. Drop the hint on uncertainty or insufficient space.
Never rewrite a call already emitted. Record whether the model followed it.

For model variants, rank only compatible, enabled chat catalog entries before
`resolveEffective` (226), initially in shadow mode. Future active routing would
supply a default for an unpinned turn so budget, capabilities, client and logs
all use the same model. Respect explicit picks, cron pins and subprocess
precedence (`agent_route.go`, `ResolveAgentPresetID`, and `loop.go:259`).
No mid-turn model swap.

### 5. Settings and precedence

Add Settings → Decisions in `internal/web/static/settings.js` alongside the TTS
provider, env-name and forced-off controls (302–344). Follow
`internal/api/tts.go:90` (`handleTTSSettings`) for authenticated GET/PUT
`/api/settings/decisions`. Persist validated non-secret settings. Resolve names
through Settings → Secrets (`internal/api/env_secrets.go:12–41`). Return only
names and availability. Never accept inline keys, log values or expose them
in state. Show the actual destination, including OpenRouter behind local MCP.

| Setting | Proposed default and semantics |
|---------|--------------------------------|
| Enabled / observe only | Off / true. Observation records would-pick, would-deny and would-route without changing control flow. |
| Provider, model, endpoint, API key env name | Jev MCP, pinned above. No automatic fallback. |
| Gates / question auto-decision / routing | Three independent opt-ins, all off. Phase restrictions still apply. |
| Margin / min confidence / sanity minimum | 20 pp / 0.85 / 0.95. Validate 0–100 points and probabilities 0–1. |
| Record metrics / include redacted text | On when enabled / off. See §6 for retention and Clear history. |
| Session override | Inherit, observe or off. May only narrow global settings. |
| Per-turn limits | 4 requests, 500 ms per call, 1.5 s total, $0.001 decision spend. Zero disables the corresponding work. |

Add a process kill switch `--decision-disable` to `Config` and `ParseFlags`
(`internal/config/config.go:13,113`). Follow the explicit disable conventions
of `AutoContinueReserve`, `AntiRepeatN` and the adjacent `StuckEscalateK` setting (141–146).
The flag overrides Settings. Global Off cancels pending calls immediately and
invalidates late results. Snapshot other settings per turn. A provider, model,
criteria or calibration change resets active use to observe until reapproved.

### 6. Measure what would have happened

Run the same eligibility checks, budgets, score validation and final freshness
check in observe mode. Stop just before applying the decision. Record **ask**
even for a .99 winner if a veto fired. A shadow pick predicts which answer
Marble would supply. It cannot tell us whether the extra rendering round would
succeed, how much time it would save or whether the operator liked the result.

**One row per opportunity.** Add `decisions` to `$MEMORY/marble.db` via
`upgradeSchema` in `internal/db/db.go` (v16 → v17 here). Follow the transactional
migration and indexes for `tool_call_log` in `internal/db/tool_log.go`.
`Registry.logEventMeta` in `internal/session/persist.go` appends sequenced
session events and `db.AppendEvent` can spill content to blobs. A separate
table lets us attach a later answer, query across sessions and expire examples
without rewriting those events or the session Markdown.

Allocate an opaque turn ID at ingress and a decision ID at each enabled hook,
before sampling or budget checks. Count the two Judge answers in §1 once.
Index by `(session_id, turn_id)` and `(mode, hook, ts, decision_id)`.
Proposed SQLite columns below are TEXT unless marked otherwise. A trailing
`?` means nullable. Use UTC RFC3339 timestamps with fixed millisecond precision and JSON encoded as TEXT.

| Columns | Meaning |
|---------|---------|
| `decision_id` (primary key), `ts`, `session_id`, `turn_id`, `tool_call_id?`, `message_id?`, `displayed_at?` | Originating turn, emitted call for a gate, stable ID and display time of the question when present. Persist the message anchor with the transcript. |
| `mode`, `hook`, `category`, `eligible` (INTEGER 0/1) | Observe or live, question/gate/tool route/model route, local class such as format or ordering, passed local scope and safety checks before resource limits. |
| `provider`, `model`, `model_revision?`, `policy_version`, `thresholds_json` | Configured target, reported revision if known, version of parser, criteria and calibration, effective minima e.g. `{"margin_pp":20,"c":0.85,"s":0.95}`. |
| `question?`, `options_json?`, `distribution_json?`, `c`, `s` (both REAL, nullable) | Redacted question, ordered array of `{id,label}`, map from ID to unrounded probability, independent confidence and sanity scores. Leave unavailable fields NULL. |
| `verdict?`, `escalated` (INTEGER 0/1), `would_action`, `would_pick_id?`, `reason_code?` | Validated winner ID or gate verdict, escalation flag, effective pick/ask/allow/deny/defer/route/no hint, selected ID only for pick or route. Use fixed codes such as parse_miss, excluded, budget, timeout, invalid, low_margin or stale. |
| `actual_outcome?`, `actual_id?`, `answer_turn_id?`, `outcome_ts?` | Pending (NULL), labelled, ambiguous, interrupted, expired, applied, failed, undone or tool status. Store the actual option, tool or model ID separately from the prediction and link a human reply to its own turn. |
| `start_offset_ms`, `latency_ms` (both INTEGER), `spend_usd_micros` (INTEGER, nullable), `spend_source` | Start relative to turn ingress, elapsed time blocking the turn at this hook, decision cost in millionths of a dollar and source (reported, estimated, reserved or unknown). Zero spend for an unissued request. |

Insert once by decision ID. Freeze the prediction before accepting a reply.
Condition updates on a pending outcome so duplicate delivery or a late provider
response cannot rewrite a label. Track live Undo separately from human labels.
Follow the `Writable()` guard in `persist.go`. In files-only mode show metrics
unavailable. On write failure flag an incomplete window, let the original turn
finish and never fall back to logging payloads elsewhere. The §2 live record
remains mandatory even when metrics are unavailable.

**Pair the answer, once.** Attach the prediction to the exact question shown
in the originating turn. A normal human reply starts another turn. At human
message intake, before starting that turn, match only the first direct reply
in the same session and branch within 24 hours of display. Require the reply
target to match the message ID if supplied. Otherwise require that question
to be the immediately preceding visible message with one pending question.
Never join by nearest timestamp. A fork, edit, intervening turn, conflicting
target or queued input predating display breaks the pair. Mark it interrupted.
Tool events, acknowledgements from sinks, approvals, cron, continuations and
harness selections cannot supply a human label.

Accept a single exact option label, explicit list marker or unique ordinal
after trimming whitespace, case folding and removing terminal punctuation.
Map yes/no only for a parsed binary preference with a fixed polarity. Match
against the original displayed options locally, even if telemetry omits text.
“Table” for option A labels A. “Either”, “A or B”, a new task or an unclear
reference closes the pair as ambiguous. Never search subsequent replies for a
better match or ask the provider to infer intent. Expire unanswered pairs
after 24 hours. **Silence is unlabelled.** Compare IDs only for labelled shadow
picks. Keep answers to abstentions available for calibration separately.

**Settings → Decisions.** Use the `settings.js` same-origin `api()` helper.
Follow `internal/api/tool_log.go` and the registrations in `internal/api/server.go`
for operator-only `GET /api/decisions?mode=observe&limit=50` (newest rows first,
cursor on timestamp and ID) and `GET /api/decisions/stats` (whole filtered
window, independent of pagination). Return 503 when storage is unavailable.
Default to seven days of observation. Share filters for time, session, mode,
hook, category, provider, model revision, policy version and threshold snapshot.
Keep unknown revisions separate. Show counts beside percentages and “no data”
for an empty denominator.

- **Coverage** is eligible questions with a valid complete Judge result divided
  by all locally eligible questions, including budget skips, errors and timeouts.
  Show all inspected finals, parse misses and exclusions alongside that funnel.
- **Would have picked** is effective shadow picks divided by all eligible
  questions. Break asks down by reason. Show **agreement** as matching IDs
  divided by labelled shadow picks, plus labelled picks / all picks and counts
  pending, ambiguous, interrupted and expired. For example, 80 valid results
  from 100 eligible questions, 40 picks and 18 matches on 20 labels give 80%
  coverage, 40% would-pick and 90% agreement on half the picks.
- Open the two disagreements in that example to compare predicted and actual
  labels, scores and thresholds, grouped by confidence and margin. Link to
  the source turn. Show a collapsed operator-only note beside the question,
  e.g. **shadow: would auto-pick table (p=0.91)**. Expand for the same detail
  and eventual answer. Join by message ID at display time. Keep the note out
  of history, audio, sinks and exports.
- Show p50/p95 added milliseconds per hook and per turn (sum serial waits,
  count overlapping waits once). Include timeout waits. Sum decision spend
  once per request, separating estimates and timeout reserves from reported
  charges. Flag unknown costs. Keep live rendering cost separate. Give gates
  and routes their own outcome tables. A successful tool call after a shadow
  deny is a review case, never an operator agreement label.

**Retention and privacy.** Keep rows locally for 30 days from capture. Purge
on startup, daily, on session deletion and on Clear history. By default retain
only IDs, scores, codes, timings, costs and harness-owned labels. Resolve other
labels from the authorized transcript on demand or show IDs alone. With
“Include redacted text” enabled, allow up to 512 characters of question and
80 per label after §3 redaction. Omit unsafe fields. Never store Judge state,
raw replies, arguments, credentials or provider error bodies in decision
telemetry. Turning text logging off clears stored excerpts and custom labels.
Turning Record metrics off stops inserts and pairing immediately, including
in-flight writes, and hides shadow notes. Clear history deletes existing rows
and invalidates pending matches. Neither control erases ordinary transcripts
or §2 Undo records. Observation still sends state to the provider until Off.

## Consequences and failure modes

- At 300 ms per gate, ten serial gates add 3 s to a 10 s turn. Four average
  Jev calls add about 1.16 s and $0.000048. Reserve one slot and 500 ms for
  an eligible final question when enabled. The extra chat round is billed
  separately and must fit ordinary turn limits. Measure both costs.
- Reserve a conservative price bound before dispatch using pinned rates and
  bounded input. Count timeouts as spent. Skip unknown or over-budget rates.
  A per-turn deadline and bounded worker pool limit slow transports. Select
  on the earlier of turn cancellation and decision timeout, discard late
  replies, retain worker slots until exit and skip on saturation.
- On outage, invalid data, timeout or exhausted budget, log one sanitized
  reason and fall through to the original tool path or original question.
  Stop remains Stop. No retry loop. Disable remaining calls for the turn
  after transport failure. Gate availability must never become a safety
  dependency.
- Scores drift by provider, revision and task. Track reliability by confidence
  and margin bucket against actual choices. Operator corrections are useful
  evidence. Silence after an automatic pick is not a positive label.

## Rollout

1. **Observe gates only.** Start with Jev MCP. Check recent rows against
   Settings → Decisions and the §6 stats endpoint. Compare p50/p95 added time,
   timeout rate, would-deny disagreements, repeat counts and lock frequency
   against disabled turns. Keep raw state out of telemetry.
2. **Observe questions, then opt in.** Check transcript notes against the
   §6 dashboard. Review coverage, would-pick rate, label yield, agreement and
   disagreement examples per revision and category. After opt-in report
   Undo rate, extra chat cost and time to completion.
   Review misses before enabling one low-stakes category per calibrated model.
   Any excluded pick disables active use pending review.
3. **Suggest routes.** Compare shadow rankings with actual calls, then enable
   hints by session. Measure acceptance, successful next steps, tool rounds,
   retries and end-to-end latency. Keep variant changes and enforced denial
   outside this rollout. Global Off rolls all three phases back immediately.

**Acceptance tests.** Replay the table in §1 plus ties, reordered IDs, missing
confidence, injected tool output, quoted lists, mixed-risk choices and pending
cards. Use a fake provider that hangs, escalates, returns malformed data or
finishes after Stop. Assert unchanged calls and final messages on fallback,
one result per call ID, no gate on preflight rejection and no recursive Jev
calls. Test a pick through save, reload, undo and fork. Verify one final sink
delivery, no audio for the intercepted question, no tool execution in the
rendering round and no second automatic pick. Disabled mode makes zero requests.

Replay the §6 example through both API views and Settings. Verify the two
disagreements link to the correct collapsed notes after reload. Test duplicate
replies, ambiguous answers followed by clear ones, silence, forks and queued
input. Assert stable denominators across pages, known latency percentiles and
one charge per Judge request. Check operator auth, limp mode, redaction,
expiry, Clear history and disabling recording mid-call. Verify no shadow text
in model history or sink output.

## Alternatives rejected

| Alternative | Reason |
|-------------|--------|
| Heuristics alone | Useful for recognizing a closed set of safe questions. They cannot reliably rank options against the user's goal. |
| Ask the base model to judge itself | Adds another generative round even on abstention, with higher expected latency and output cost. |
| Run the jev-gateway npm bridge | Adds process supervision and another credential path where the installed MCP server already provides both operations. |
| Filter in a sink or the UI | Too late to prevent history, audio and other clients from seeing the question. Neither owns the live turn or its budgets. |

## Open questions for the operator

1. Are display format and ordering the right first categories? Should binary
   preferences stay observe-only until separately measured?
2. What minimum label count, label yield and agreement should each model
   revision and category meet before activating the proposed 20 pp / 0.85 / 0.95 rule?
3. Which sessions must stay local, even for observation? Should those require
   self-hosted Clef or simply skip decisions?
4. Is 1.5 s per turn acceptable for checks, and should gates ever enforce
   denial after the advisory rollout?
5. Are a 24-hour reply window and 30-day local retention appropriate for all
   sessions, or should some sessions disable metrics entirely?
