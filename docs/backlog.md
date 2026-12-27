# Marble backlog — bugs and deferred work

Working list of defects and small design debt. Big design work belongs in `adr/`.
Code fixes do **not** land here; this file is the parking lot so a bug survives
whatever branch is in flight.

Entry format: `BUG-nnnn` / `FEAT-nnnn`, status (`open`, `mitigated`, `fixed`,
`wontfix`), area, then the write-up. Newest at the bottom of its section.

---

## Open

### BUG-0001 — MCP cold start: one slow server starves the rest (shared 30s launch window)

**Status:** open — mitigated locally by config, harness unchanged
**Area:** `internal/mcp`, `cmd/marble-harness/main.go`, `internal/api/settings.go`
**Found:** 2026-10-23, tavily MCP tools silently absent from tool list
**Severity:** high (silent partial capability loss at every boot)

#### Symptom

`mcp_tavily_*` tools missing from the session tool list after a harness restart.
No error in the UI; the model simply has no weather/finance web tool. Key was
never the problem: `TAVILY_API_KEY` valid, REST endpoint answered on first call,
server ran fine standalone under `npx`.

#### Observed

```
17:09:09 mcp: connected gopls (stdio) tools=14 resources=2 prompts=2
17:09:38 mcp: server "tavily" failed: initialize tavily: context deadline exceeded
17:09:38 mcp: server "jev" failed: start jev: context deadline exceeded
17:09:39 mcp: config=… servers_ok=1 tools=14
```

Same failure at 19:53 on the next restart. Note the second line: **jev did not
even get a chance to spawn.** gopls took 2s, tavily ate the remaining 28s, and
the deadline was already spent when jev's turn came.

#### Root cause

`cmd/marble-harness/main.go:123`:

```go
ctxMCP, cancelMCP := context.WithTimeout(context.Background(), 30*time.Second)
mcpMgr.Start(ctxMCP, fc)
```

`Manager.Start` (`internal/mcp/manager.go:62`) walks `fc.MCPServers` **serially**
and passes that single ctx to every `ConnectStdio`/`ConnectHTTP`. In
`internal/mcp/stdio.go:25` the ctx is both the `exec.CommandContext` parent and
the base of the initialize deadline. Consequences:

1. **Shared, hard-coded deadline.** 30s is wall-clock for *all* servers together,
   not per server. Configurable `--mcp-timeout` (60s default) is capped in
   practice by the outer 30s.
2. **Head-of-line blocking.** Total boot is the *sum* of server startups.
3. **Cascading kills.** A late server inherits an expired ctx: `start jev:
   context deadline exceeded` — it is killed before it ever runs.
4. **`npx -y …@latest` is a network operation.** `@latest` forces a registry
   resolve (and often a full package-tree fetch) on every cold boot. Reproduced
   locally: pinned local install starts in **409ms**; unpinned `npx @latest`
   exceeded the window.
5. **Failure is quiet.** Only a log line + an entry in `Health()`. No retry, no
   UI badge, no "retry" affordance. The operator discovers it hours later when a
   tool is simply absent.

#### Mitigation in place (config only)

`mcp.json` tavily entry repointed from `npx -y tavily-mcp@latest` to a pinned
local install: `node ~/tools/tavily-mcp/node_modules/tavily-mcp/build/index.js`,
tavily-mcp **0.2.22**, 126 packages, cold start **409ms**, no network. All five
tools (`tavily_search`, `extract`, `crawl`, `map`, `research`) verified against
an `initialize` + `tools/list` handshake. A REST fallback (`finance-data/tsearch.sh`)
covers the window until the harness is reloaded.

This papers over the bug: **any** unpinned or slow MCP server reintroduces it,
and every future server is exposed to a shared budget it does not own.

#### Fix plan

**P0 — stop the cascade (small, self-contained, ship first)**

1. In `Manager.Start`, derive a timeout per server instead of reusing the caller
   ctx: `sctx, cancel := context.WithTimeout(ctx, startTimeout)` around each
   connect + discover block. One server's latency can then never expire another's
   ctx. This alone fixes the `jev` casualty.
2. Start each server in its own goroutine, collect results, then build
   `tools`/`toolIndex`/`resources`/`prompts`/`status` under the existing mutex
   (single-threaded assembly — do not reason about lock ordering inside workers).
   Boot becomes `max(server)` instead of `sum(server)`.

**P1 — make the window explicit and survivable**

3. New flag `--mcp-start-timeout` (default 120s) for spawn + initialize +
   discovery, kept distinct from `--mcp-timeout` which stays the per-call bound.
   Delete the two hard-coded 30s ctxs (`main.go:123`, `settings.go:319`).
4. Per-server override in `mcp.json`: `"start_timeout": "180s"` for known-slow
   launchers. Validate/clamp on load.
5. Fix `Reload` semantics. Today (`manager.go:171`) `Close()` runs first, so a
   reload that then times out **destroys working sessions** (you lose gopls as a
   side effect of a tavily edit). Build into a fresh candidate `Manager`, swap
   pointers on success, close the old one after.

**P2 — never block boot, never fail silently**

6. Kick MCP start off in a goroutine; listen on HTTP immediately. Sessions started
   before tools land must not cache a snapshot — they don't today
   (`tools.Registry.Specs()` calls `MCP.Specs()` live per turn), so a late
   connect just works.
7. Bounded retry with backoff for transient launches (cold npm cache, registry
   blip): 3 attempts at ~1s / 4s / 16s, per server, inside the start budget.
8. Observability: extend `ServerStatus` with `phase` (`spawn|initialize|
   tools_list`), `elapsed_ms`, `attempt`, `pinned bool`, and a `retryable` flag.
   Surface it in Settings → MCP and the health badge: yellow "tavily degraded —
   initialize timeout after 30s — Retry". A Retry button POSTs the existing
   settings route.
9. Config-load lint: warn (log + UI) when a stdio command is `npx`/`bunx`/`uvx`
   with an unpinned or `@latest` package — the exact shape that caused this.
   README MCP section gets a "pin your launcher" paragraph.

**P3 — nice to have**

10. Boot self-warm at config save: spawn each server once, measure, report
    startup ms per server in the settings response.
11. Expose `mcp_start_total` / `mcp_start_failures{server}` counters if a metrics
    surface exists by then.

#### Tests

- `stdio_test.go`: fake stdio server that sleeps past the budget before answering
  `initialize` → assert *it* fails and a sibling server in the same config
  connects. Regression test for the cascade.
- Two fake servers each sleeping ~budget/2 → assert total start ≈ max, not sum.
- `Reload` with one bad server → assert the previously healthy session still
  answers `tools/list`.
- Config lint: `npx -y pkg@latest` produces the warning; `node /abs/index.js`
  does not.

#### Acceptance criteria

With tavily back on `npx -y tavily-mcp@latest` and a **cold** npm cache:

- harness reaches HTTP listen before MCP startup completes;
- tavily connects (or retries into success) inside the start budget;
- `gopls` and `jev` connect regardless of tavily's outcome;
- `servers_ok=3` in the boot log — no cascade;
- a failed server is visible in Settings → MCP with phase + elapsed, one click to
  retry.

#### Notes

- Not to be confused with `--mcp-disable` or the ADR-0006 soft cap
  (`MaxTools = 64`) — the cap was not involved at 21 tools.
- Whoever takes this: `feat/overage-rescue` is in flight; this touches
  `main.go` and `settings.go`, so rebase or take a clean branch off `main`.
