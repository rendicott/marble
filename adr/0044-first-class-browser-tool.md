# ADR-0044: First-Class Local Browser Tool — Persistent Chrome Profile, CDP, and Human Login Handoff

| Field | Value |
|-------|-------|
| **Status** | **Accepted** (2026-12-27) |
| **Date** | 2026-12-27 |
| **Author** | Marble (grok) |
| **Deciders** | Project owner |
| **Tags** | tools, browser, CDP, chrome, profile, auth, settings, security, thrash |
| **Extends** | ADR-0005 (tools & agent loop), ADR-0006 (MCP / `$MEMORY/*.json`), ADR-0007 (Settings UI), ADR-0012 (`web_fetch`), ADR-0020 / 0021 (peer browser), ADR-0022 (thrash rails), ADR-0027 (`tts.json`), ADR-0028 (`sinks.json`) |
| **Evidence** | Harness host currently has Google Chrome 150.0.7871.114 and Chromium 159.0.8154.58 (snap). `web_fetch` (ADR-0012) is cookieless HTTP. Peer `computer_browser_*` exists only when a Marble Peer is bound. `docs/modern-harness-techniques.md` §2.5 records the gap: no local persistent browser. |
| **Code references** | `file:line` citations verified against `cb8dfdc`, 2026-12-27. Line numbers will drift; the named symbols are the durable reference. |

## Context

Marble can fetch a URL (`web_fetch`, ADR-0012 non-goal: “Full headless browser / Playwright”) and it can drive a **remote** peer browser (`computer_browser_ensure|tabs|open|snapshot|act` in `internal/tools/specs.go:385–424`, dispatched in `internal/tools/registry.go:344–353`, forwarded by `Registry.computerBrowser` / `computerBrowserEnsure` in `internal/tools/computer.go:667–736`). Neither path gives the **harness host** a first-class, cookie-bearing browser the agent can use when no peer is bound, or when the work is local (`localhost` apps, operator SaaS already signed in on this machine).

Three Chrome/Google constraints make a naive “launch headless Chromium and type the password” design fail:

1. **Chrome 136+ ignores `--remote-debugging-port` and `--remote-debugging-pipe` on the default user-data directory.** The switches are honoured only with a **non-default** `--user-data-dir`. Google’s stated reason is cookie theft via CDP after App-Bound Encryption. A non-standard directory uses a different encryption key. [Chrome for Developers, 2025-03-17](https://developer.chrome.com/blog/remote-debugging-port). Pointing `--user-data-dir` at the real default path written differently is still the default directory.
2. **Copying the daily profile into a debug directory does not restore cookies.** App-Bound / OS-key encryption binds ciphertext to the original directory and machine; Chromium later refused to decrypt App-Bound data under a custom `--user-data-dir` ([crbug 394919677](https://issues.chromium.org/issues/394919677)). The peer tool text still says “mirror keeps cookies/logins” (`specs.go:385`); that claim is no longer a reliable local strategy. Sign in **inside** the debug profile.
3. **Google refuses sign-in from browsers it classifies as automated or embedded.** Help text: Google may stop sign-ins from browsers “being controlled through software automation rather than a human” or “embedded in a different application” ([Sign in with a supported browser](https://support.google.com/accounts/answer/7675428)). The interstitial is “Couldn’t sign you in / This browser or app may not be secure.” Signals include `navigator.webdriver`, headless fingerprints, `--enable-automation`, and embedded webviews. Passkeys and 2FA need a real window and a human.

Chrome 144 added a sanctioned attach path: the operator enables remote debugging at `chrome://inspect/#remote-debugging`; each WebSocket then requires an **Allow remote debugging?** click, and Chrome shows “being controlled by automated test software.” ([Chrome DevTools MCP blog, 2025-12-11](https://developer.chrome.com/blog/chrome-devtools-mcp-debug-your-browser-session)). That path can inherit the **running daily profile**. It is attach-only, consent-gated, and unsuitable as the default unattended loop.

`computer_confirm` already gives a human Accept/Deny card and a Tailscale-reachable `/confirm/{id}` page (`specs.go:426`, `computer.go:738–827`, `internal/api/server.go:92`). That path is peer-tied today (`handleConfirmPage` refuses when `PeerHub` is nil, `confirm_page.go:26–28`) and times out at 120 s — too short for a passkey prompt. Local login needs the same human gate, unbound from a peer, with a longer clock.

This ADR adds a **local** browser the harness owns, complementary to peer `computer_browser_*`. It designs around a human completing Google login in a profile the operator owns.

## Decision

Add `internal/browser`: discover or launch Chrome/Chromium, attach over CDP on loopback, persist state in a real `--user-data-dir`, and expose local tools that reuse the peer action vocabulary and ADR-0022 rails. Default profile is Marble-managed under `$MEMORY/browser/profiles/<name>`. Google sign-in is a **headful human handoff**, never an agent-typed password.

### 1. Persistent profile, headful-first login

Launch always passes `--user-data-dir=<resolved non-default dir>` and `--profile-directory=<dir>` when the user-data dir holds named profiles. Cookies, localStorage, IndexedDB, and logins survive process restart and later Marble sessions because they live on disk in that directory.

**Google login is never automated.** Sequence:

1. Operator (or first `browser_ensure`) opens the configured profile **headful**.
2. Operator completes Google email, password, passkey, and 2FA **by hand** in that window.
3. Chrome writes the session into the profile. Later agent turns inherit it.

Launch flags for the agent-driven Chrome: no `--enable-automation`; do not set a custom user-agent; prefer installed Google Chrome over Chromium/Chrome for Testing when the task needs Google. Headless is allowed for non-Google work after the profile is already signed in. Any navigation whose URL or snapshot matches a Google auth wall (`accounts.google.com`, `signin/rejected`, “Couldn’t sign you in”, “may not be secure”, passkey/2FA interstitial) **must** raise the headful window and start login handoff (§4). Headless Google sign-in is out of scope.

Selecting a named profile (`Default`, `Profile 1`, …) **under the real User Data dir** (`~/.config/google-chrome`, `~/Library/Application Support/Google/Chrome`, `%LOCALAPPDATA%\Google\Chrome\User Data`) is a config option, with this rule: **launch+CDP against that default user-data dir is refused** on Chrome 136+. `--profile-directory=Profile 1` does not help: the user-data dir is still the default. The Settings UI explains why and offers (a) a Marble-managed empty profile the operator signs into, or (b) P2 attach via `chrome://inspect` to the already-running daily Chrome.

Default-dir detection (any match → refuse launch+CDP):

| OS | Default User Data dir |
|----|------------------------|
| Linux | `$HOME/.config/google-chrome`, `$HOME/.config/chromium`, snap `~/snap/chromium/common/chromium` |
| macOS | `$HOME/Library/Application Support/Google/Chrome`, `…/Chromium` |
| Windows | `%LOCALAPPDATA%\Google\Chrome\User Data`, `%LOCALAPPDATA%\Chromium\User Data` |

Resolve both sides with `filepath.EvalSymlinks` before compare. A second Chrome launched at a dir another process already owns hands off and exits; `browser_ensure` then attaches if that process is already debugging, otherwise returns `profile_busy` naming the holder.

Launch argv (managed, headful, ephemeral port):

```text
<binary> --user-data-dir=<resolved> --profile-directory=<Default|Profile N>
         --remote-debugging-address=127.0.0.1 --remote-debugging-port=<n>
         --no-first-run --no-default-browser-check
```

Omit `--headless`, `--enable-automation`, `--disable-blink-features=AutomationControlled`, and any user-agent override. Those flags are either unnecessary for a real installed Chrome or are themselves automation signals. Headless, when configured, adds `--headless=new` only after the profile is already signed in and the current URL is not a Google auth wall.

### 2. Config: `$MEMORY/browser.json`, `--browser-config`, Settings → Browser

Follow `tts.json` / `sinks.json` / `mcp.json`:

| Piece | Precedent |
|-------|-----------|
| File | `$MEMORY/browser.json`. Missing file → disabled defaults (tools hidden or `browser_ensure` returns a setup hint). |
| Flag | `--browser-config` on `Config` / `ParseFlags`, empty → `$MEMORY/browser.json`. Same shape as `--tts-config` / `--sinks-config` / `--mcp-config` (`internal/config/config.go:67–73,153–158`). |
| Kill switch | `--browser-disable`, same convention as `--tts-disable` (`config.go:72,157`). |
| Resolve | `browser.ResolveConfigPath(explicit, memoryRoot)` copied from `tts.ResolveConfigPath` (`internal/tts/config.go:44–56`). |
| HTTP | Authenticated `GET/PUT /api/settings/browser`, following `handleTTSSettings` (`internal/api/tts.go:90`) and the `/api/settings/` switch (`internal/api/settings.go:39–42`). POST actions: `probe`, `open_login`, `logout`. PUT may send the whole config or `{default_profile}` alone. |
| UI | New Settings nav button `data-sec="browser"` beside TTS/Sinks (`internal/web/static/index.html:169–183`). Binary picker, profile picker, default profile, headless/headful, launch vs attach, CDP endpoint, allowed origins, sign-in policy. |
| Export | Add `browser.json` to `bundleRootFiles` (`internal/state/export.go:23–25`). **Do not** export profile directories (cookie stores). |

Binary auto-discover order: configured path; `google-chrome`; `google-chrome-stable`; `google-chrome-beta`; `chromium`; `chromium-browser`; `/opt/google/chrome/chrome`; snap `chromium`; Chrome for Testing if present. Settings shows the resolved path and `chrome://version`-equivalent `--version` output.

Example `browser.json`:

```json
{
  "enabled": true,
  "binary": "",
  "mode": "launch",
  "headless": false,
  "cdp_bind": "127.0.0.1",
  "cdp_port": 0,
  "attach_endpoint": "",
  "default_profile": "marble",
  "signin_policy": "human_handoff",
  "allowed_origins": [],
  "profiles": {
    "marble": {
      "kind": "managed",
      "user_data_dir": "",
      "profile_directory": "Default",
      "label": "Marble default"
    },
    "daily-default": {
      "kind": "system",
      "user_data_dir": "",
      "profile_directory": "Default",
      "label": "Daily Chrome Default (attach-only on Chrome 136+)"
    },
    "daily-p1": {
      "kind": "system",
      "user_data_dir": "",
      "profile_directory": "Profile 1",
      "label": "Daily Chrome Profile 1 (attach-only on Chrome 136+)"
    }
  }
}
```

| Field | Semantics |
|-------|-----------|
| `binary` | Empty = auto-discover. |
| `mode` | `launch` (harness starts Chrome) or `attach` (connect to `attach_endpoint` or a Chrome already listening). |
| `headless` | Default `false`. Login handoff forces headful regardless. |
| `cdp_port` | `0` = ephemeral loopback port. Non-zero must still bind `127.0.0.1` only. |
| `kind: managed` | Empty `user_data_dir` → `$MEMORY/browser/profiles/<name>`. |
| `kind: system` | Empty `user_data_dir` → platform default User Data dir; `profile_directory` is `Default` / `Profile 1` / …. Launch+CDP refused on Chrome 136+ (§1). |
| `signin_policy` | `human_handoff` (only allowed value in v1). |
| `allowed_origins` | Empty = any `http(s)` URL. Non-empty = scheme+host allowlist; others error before navigate. |
| Per-session override | Session field `browser_profile` (and optional `headless`) may only pick a name already in `profiles`. Stored with the session, shown in session info. |

`browser_configure` is **operator Settings / `browser.json` only**. The agent may `browser_profile` `action=list|status|select` among configured names. Creating a system-profile pointer or changing `cdp_bind` is operator-only.

Settings → Browser fields: Enabled; binary (auto + discovered list + custom path); mode launch/attach; headless; CDP port (`0` = ephemeral); attach endpoint; default profile switcher (name + kind + default badge; PUT `default_profile`); session override note when the current session pins a profile (override wins); profile table (name, kind, user-data-dir, profile-directory, label) with a per-profile **Log out**; allowed origins (one host per line); sign-in policy (read-only `human_handoff` in v1); **Open profile for login** (starts headful Chrome on the selected managed profile, no CDP required for the human step); **Probe** (`--version` + loopback `/json/version` if already listening). Save writes `browser.json` atomically, same as TTS Save (`settings.js:368`). **Log out** is operator-only: managed profiles clear cookies/cache (CDP if Chrome is running, otherwise wipe `$MEMORY/browser/profiles/<name>` contents); system/attach-only profiles are refused.

`main` resolves the path next to TTS (`cmd/marble-harness/main.go:138`) and constructs `browser.Manager` before tools are registered.

### 3. Tool surface — split tools, shared act vocabulary

**Pick split tools**, matching the peer: `computer_browser_ensure|tabs|open|snapshot|act` already exist, and ADR-0022 fingerprints, click-class lock, eval-mutate, wait budget, and bot-wall detection are keyed by **tool name** (`thrash.go:164–180,292–306,444–470,579–587`). One mega-`browser` tool would force every rail to unpack `action` twice and would diverge from the peer path P2 is meant to unify. `watch` is action-dispatched because it is one lifecycle (`specs.go` / ADR-0041); browser work is five different verbs.

| Tool | Role |
|------|------|
| `browser_ensure` | Resolve config, take the profile lock, launch or attach, return `{profile, binary, endpoint, headless, tabs}`. `force=true` restarts **this** debug Chrome only. |
| `browser_tabs` | List tabs (id, title, url). |
| `browser_open` | Navigate / new tab. Honours `allowed_origins`. |
| `browser_snapshot` | Accessibility / simplified DOM text for the active tab (LLM-cheap). Optional screenshot attachment via existing ADR-0019 staging. |
| `browser_act` | Same actions as peer: `click_button\|click_text\|open\|click\|type\|press\|eval\|wait\|set_input_files`. `open_gmail` / `search_gmail` stay peer-only. |
| `browser_profile` | `list` / `status` / `select` (session override). No cookie dump. |
| `browser_handoff` | Login / human step. See §4. |
| Settings `logout` | Operator POST `/api/settings/browser` `{action:logout, profile}`. Not an agent tool. |

Specs go in `allSpecs()` via `spec()` (`specs.go:5,766`). Dispatch is new `case` arms in `Registry.executeObserved` (`registry.go:200,344–353`). `Registry` gains `Browser *browser.Manager`, wired from `main` like `Watch` (`registry.go:112`). System prompt (`internal/session/session.go:283–288`) gains one local-browser paragraph: prefer `browser_*` on the harness host; `computer_browser_*` remains the peer path; Google walls → `browser_handoff`.

`browser_act` description copies the peer steering (`specs.go:413`): prefer `click_button` for labelled buttons; `wait` uses `text=` / `target=` / `x=timeout_ms`; on `cdp timeout` / `not_found` / `ambiguous` / `bot_wall` stop CDP retries, snapshot or screenshot, or hand off.

House-form specs (same `spec()` helper as the peer tools):

```go
spec("browser_ensure", "Start or attach the local Chrome/Chromium for this session's profile "+
	"(persistent --user-data-dir; cookies/logins survive). Call before other browser_* tools. "+
	"force=true restarts only the Marble-managed debug Chrome, never the operator's daily browser. "+
	"Google sign-in is a human step: if the profile is logged out, call browser_handoff.",
	map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"force":   map[string]interface{}{"type": "boolean"},
			"profile": map[string]interface{}{"type": "string", "description": "configured profile name; empty = session override or default_profile"},
		},
	}),
spec("browser_act", "Local Chrome CDP. actions: click_button|click_text|open|click|type|press|eval|wait|set_input_files. "+
	"Prefer click_button for labeled buttons; click_text for links/rows. wait: text=substring and/or target=CSS, x=timeout_ms. "+
	"set_input_files: absolute workspace paths. On cdp timeout / not_found / ambiguous / bot_wall / auth_wall — STOP CDP retries; "+
	"browser_snapshot, then browser_handoff if a human/Google/OTP step is needed. Never type a Google password.",
	map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"action": map[string]interface{}{"type": "string", "description": "click_button|click_text|open|click|type|press|eval|wait|set_input_files"},
			"target": map[string]interface{}{"type": "string"},
			"text":   map[string]interface{}{"type": "string"},
			"x":      map[string]interface{}{"type": "integer"},
			"y":      map[string]interface{}{"type": "integer"},
		},
		"required": []string{"action"},
	}),
spec("browser_handoff", "Ask the operator to finish a human browser step (Google login, passkey, 2FA, captcha) "+
	"in the headful profile window. Default DENY after 10 minutes. Surfaces an Accept/Deny card and /confirm/{id}. "+
	"Do not type credentials. Resume only after accepted=true and a follow-up snapshot shows the wall is gone.",
	map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"prompt": map[string]interface{}{"type": "string"},
			"reason": map[string]interface{}{"type": "string", "description": "google_login|passkey|2fa|captcha|other"},
		},
		"required": []string{"prompt"},
	}),
```

`browser_tabs`, `browser_open`, `browser_snapshot`, and `browser_profile` follow the same pattern as `specs.go:393–411`, minus `computer_id`.

**Shared backend.** Introduce `browser.Driver` with `Ensure`, `Tabs`, `Open`, `Snapshot`, `Act`. Local Chrome is the first implementation. Peer tools keep calling `peerCall`; P2 moves the **action names, snapshot shape, bot-wall strings, and thrash classification** onto that interface so local and peer do not drift. Do not require the peer binary to change in P0.

**Thrash.** Extend every `computer_browser_*` case in `internal/tools/thrash.go` to the local names: fingerprints (`:164–180`), `isComputerClickClass` (`:292–306`), eval-mutate (`:444–456`, `EvalMutateMax` default 5, `config.go:53,148`), wait streak (`:463–470,579–587`), fail-result strings including `bot_wall` (`:599–611`). `isComputerTool` today is `strings.HasPrefix(name, "computer_")` (`:275–277`); treat `browser_*` as the same escalate family so stuck local browsing raises the ADR-0022 lock and points at `browser_handoff` / confirm. Sleep-only shell already tells the model to use browser `wait` (`config.go:147`).

When CDP fails locally there is no peer desktop. Fallback is `browser_snapshot`, an attached screenshot of the **browser window**, `browser_handoff`, or report — not `computer_screenshot`.

### 4. Login handoff primitive

`browser_handoff` is the local analogue of `computer_confirm` (`specs.go:426–434`, `computer.go:738–827`, UI card + `/confirm/{id}` at `internal/api/server.go:92` and `internal/api/confirm_page.go:10`). Confirm today is peer-tied (`handleConfirmPage` requires `PeerHub`). Handoff **must** work with no peer: store pending confirms on the harness, reuse the Accept/Deny card and Tailscale-reachable `/confirm/{id}` link (`config.PublicURL`, `config.go:25–27`).

Trigger: agent calls `browser_handoff`, **or** `browser_open` / `browser_act` / `browser_snapshot` detects a Google auth wall and returns `auth_wall` with a hint to call `browser_handoff` (same shape as today’s CDP-fail steer in `computer.go:678–705`).

On handoff:

1. Force the profile Chrome **headful** and raise the window (relaunch headful if the process was headless; same `--user-data-dir`).
2. Surface Accept/Deny: prompt names the profile and the URL; risk `auth`. Default **Deny**. Timeout **10 minutes** (Google 2FA/passkey exceeds the 120 s `computer_confirm` default).
3. Agent **stops** typing into the Google form. No password, OTP, or cookie values in tool args or results.
4. Accept = operator finished the human step; harness snapshots and returns whether the wall is gone. Deny / timeout leaves the wall in place and tells the agent to stop.

Pending handoff blocks other `browser_*` mutators the same way pending `computer_confirm` blocks `computer_*` (`thrash.go:350–364`).

Auth-wall detector (local, no model): URL host `accounts.google.com` or path containing `/signin/`; snapshot/body contains `Couldn't sign you in`, `This browser or app may not be secure`, `signin/rejected`, `Verify it's you`, or a passkey/WebAuthn prompt. Bot-wall strings already used for the peer (`bot_wall`, `akam-sw`, `computer.go:698–701`) stay in force and do **not** start a Google handoff.

Confirm plumbing for P1: a harness-owned pending-confirm map (id, session, prompt, risk, expiry) independent of `PeerHub`. `OnPeerConfirm` (`registry.go:89–91`) already notifies the session UI; reuse that callback with `"source":"browser_handoff"`. `handleConfirmPage` must resolve harness-owned ids when `PeerHub` is nil. Session JSON already has `Confirm` (`internal/session/session.go:23`).

### 5. Security

| Rule | Detail |
|------|--------|
| CDP bind | `127.0.0.1` / `::1` only. Refuse `0.0.0.0`, LAN, Tailscale. `attach_endpoint` must be loopback. Never publish the port in mpub, sinks, or tool results beyond `127.0.0.1:<port>`. |
| Profile = secret | Cookies, `Login Data`, localStorage dumps, `document.cookie`, and CDP `Network.getCookies` **never** appear in transcripts, tool results, logs, or `browser_profile` status. Status returns signed-in **origins** (host only) if cheap; otherwise `signed_in: unknown`. `Registry.Execute` already scrubs secrets (`registry.go:195`); add cookie/token patterns for browser results. |
| Confirm gates | `browser_handoff`; `browser_ensure force=true`; navigating to a new origin when `allowed_origins` is empty **and** the act is destructive (submit payment, delete, send mail) — agent calls handoff/confirm first. |
| Profile lock | One Chrome process per resolved `user-data-dir` (Chrome’s own singleton). `browser.Manager` holds a lock file `$MEMORY/browser/locks/<hash>.lock`. Concurrent sessions **share** the process and **queue** CDP commands (depth 1 per profile, same idea as peer action queue). A second launch against a live dir attaches instead of starting a doomed child. |
| Isolation | Managed profiles live under `$MEMORY/browser/profiles/` with `0700`. System-profile attach is opt-in and labelled as inheriting the daily cookie jar. |
| Origins | `file://`, `chrome://` (except the inspect setup hint), and non-allowlisted hosts are rejected when the allowlist is non-empty. |
| Disable | `--browser-disable` hides tools and refuses Settings PUT. |

### 6. Process model

`internal/browser.Manager` owns discovery, launch (`exec.Command` with `--user-data-dir`, `--remote-debugging-port`, `--no-first-run`, `--no-default-browser-check`), attach (`GET http://127.0.0.1:<port>/json/version` → websocket), and shutdown. Prefer a Go CDP client already compatible with `gorilla/websocket` (`go.mod`); Playwright/Node is not a harness dependency. On harness SIGTERM, leave a **managed** Chrome running if the operator enabled “keep browser open”; otherwise close only processes this harness started. Never kill the operator’s daily Chrome.

### 7. Relationship to what already exists

| Subsystem | Relationship |
|-----------|--------------|
| `web_fetch` (ADR-0012) | Unchanged. Cookieless GET. Use `browser_*` when the page needs JS or a login. |
| Peer `computer_browser_*` | Unchanged in P0. Bound peer → peer tools. No peer, or work is on the harness host → local `browser_*`. Prompt names both. |
| `computer_confirm` | Peer high-risk gate. Local login uses `browser_handoff` with the same card/`/confirm/{id}` UX. |
| ADR-0022 thrash | Local names join the computer escalate family. Sleep-shell hint (`thrash.go:332`) also names `browser_act action=wait`. |
| MCP browser servers | Optional extras. Native tools own profile config, locking, and secret redaction. |
| Settings / `$MEMORY/*.json` | Same load/save/flag pattern as TTS, sinks, MCP. |
| `state export` | `browser.json` yes; `$MEMORY/browser/profiles/` no. |

### 8. Testing

**Unit.** Default-dir table refuses launch; managed dir under `$MEMORY/browser/profiles/x` is accepted; cookie/`Set-Cookie`/`document.cookie` fixtures are redacted; lock file grants one holder and a second `Ensure` attaches or returns `profile_busy`; `browser.json` missing → disabled; `--browser-disable` wins over `"enabled": true`; `allowed_origins` rejects a host before navigate.

**Thrash.** Existing `computer_browser_act` cases in `thrash_test.go` duplicated for `browser_act`: click-class lock, eval-mutate cap, wait streak, `bot_wall` fail streak.

**Handoff.** Fake confirm resolver: Accept resumes; Deny/timeout returns `accepted:false`; pending handoff blocks `browser_act`; `/confirm/{id}` works with `PeerHub == nil`.

**Live (manual, P1).** Operator signs into Google once in the managed headful profile; harness restart; `browser_open` Gmail; snapshot shows inbox, not an auth wall. Repeat with headless after login. Confirm a copied daily profile does **not** restore the daily Google session.

## Consequences

- Local turns can open Gmail/Docs/GitHub **after** a one-time human login in the Marble profile, without binding a peer.
- Daily Chrome cookies stay in the daily profile. The agent profile is a separate jar the operator fills on purpose.
- Headful Chrome on the harness host needs a display (the same class of constraint as a desktop peer). Headless works for already-authenticated non-Google pages; Google re-auth still needs a window.
- Tool list grows by seven names. Thrash tables grow in parallel. Prompt text must distinguish `browser_*` (local) from `computer_browser_*` (peer).
- `$MEMORY/browser/` becomes secret material, same class as `$MEMORY/env`. Backups and `state export` must exclude profile dirs.
- Peer `computer_browser_ensure` copy that promises a cookie-preserving mirror should be revisited in the peer repo; this ADR does not change peer code in P0.

**Risks**

| Risk | Mitigation |
|------|------------|
| Operator points config at the real User Data dir and CDP silently fails (Chrome 136) | Detect default dir; refuse launch; Settings explains attach-only vs managed profile. |
| Agent tries to complete Google login | Auth-wall detector + handoff; no credential args on any `browser_*` tool. |
| Cookie exfil via `eval` | `eval` cannot be used to return `document.cookie` / storage dumps; redact matches; eval-mutate cap. |
| Two sessions fight one profile | Lock + queue; `browser_ensure` reports `busy` with holder session id. |
| Headless host with no DISPLAY | `browser_ensure` fails with a display hint; login handoff cannot proceed. |
| Snap Chromium confinement | Prefer distro/Google Chrome; document snap user-data paths. |
| Attach to daily Chrome (P2) | Per-connection Allow dialog; never the unattended default. |

## Implementation plan

**P0 — launch + attach + snapshot + act on a persistent profile** — **done**

- `internal/browser` Manager, loopback CDP, managed profile dir, lock file.
- `$MEMORY/browser.json` load, `--browser-config`, `--browser-disable`.
- Tools: `browser_ensure`, `browser_tabs`, `browser_open`, `browser_snapshot`, `browser_act`.
- Thrash wiring for the new names. Prompt paragraph.
- Tests: refuse default user-data-dir launch; cookie strings redacted; lock contention; act vocabulary table.

**P1 — login handoff + Settings UI + profile picker** — **done**

- `browser_handoff` + harness-only confirm cards (no PeerHub).
- Auth-wall detection on snapshot/open.
- Settings → Browser, `GET/PUT /api/settings/browser`, session profile override, `browser_profile`.
- Headful relaunch path. 10-minute handoff timeout.

**P2 — parity and unified backend** — **done**

- Shared `browser.Driver` used by local tools; peer tools keep RPC but share snapshot/act schema and bot-wall strings.
- `open_gmail` / `search_gmail` remain peer-only.
- Chrome 144 `chrome://inspect` attach to a running daily profile, consent required, labelled in Settings. Loopback `attach_endpoint`; refused CDP names inspect vs a managed profile. Attach-mode handoff raises the existing window and does not relaunch.
- Local snapshot still returns accessibility/DOM text; a dedicated window screenshot attachment was not required for the P2 driver/attach/peer-parity cut.

P0 is useful without P1 for already-public pages and for profiles the operator signed into by launching Chrome themselves. P1 is required before claiming “can actually log in with a Google account.”

**P3 — credential sync: the agent can change a password on the operator’s behalf and the vault follows** — **proposed 2026-12-28**

Motivation: during a MyTime password reset the agent filled the form with a scripted value setter (`HTMLInputElement.value` + input events). Chrome’s password-capture heuristics never fired, so the new credential did not enter the Google Password Manager vault and did not sync to the operator’s devices. The agent “knows” a password only via the transcript — the worst place for it. P3 makes the managed profile’s vault the single source of truth for web credentials the agent reads or rotates.

### P3.1 `browser_credentials` tool

| Action | Behavior | Result echoes |
|--------|----------|---------------|
| `list` | Enumerate vault entries for the resolved managed profile (origin, username, changed_at). | origin + username only; never the secret. |
| `lookup` | One entry by `origin` (+ optional `username`). | `password_present: bool`, username, times; **never** the secret. |
| `fill` | Read the secret inside the harness process and type it into the focused field of the active tab (or `target=` selector) using native key events. | `filled: true`, field selector, origin. The secret never appears in the tool result, the transcript, or logs. |
| `store` | Add/update `origin + username + password` in the profile vault. | origin + username + `synced_via`. Refuses system/attach profiles. |

Gates and rails:
- `store` requires `computer_confirm`-style Accept (new local risk class `credential_write`) — an agent cannot silently mint vault entries.
- `fill` is allowed unattended (it moves a secret into a page the operator already navigated to) but is logged in `tool_log` with origin/username only.
- Thrash: repeated `fill` failures on the same origin escalate like auth streaks; `list`/`lookup` are cheap and uncapped.
- Redaction: `password` is a masked arg name in `registry.Execute` scrubbing (same class as Settings → Secrets), so a model that pastes a secret into an arg still gets it masked in the transcript.

### P3.2 Vault write path (Linux managed profile)

Priority order, first that works:
1. **CDP to `chrome://password-manager/passwords`** — add/edit through the page’s own UI when the target is attachable (WebUI pages that permit CDP differ from `chrome://settings`; probe at implementation time).
2. **Direct `Login Data` write** — Chrome stopped (manager shutdown), SQLite upsert into `logins` via `modernc.org/sqlite`, secret encrypted with the profile’s OS keyring key (`Chrome Safe Storage` via D-Bus Secret API; legacy fallback key `peanuts`, version tag `v10`/`v11` accordingly), Chrome restarted. Sync uploads on next start.
3. **Capture-by-typing** — see P3.3: perform the site’s own save prompt. If neither write path works, `store` returns `unsupported` with that hint.

Read path (`fill`/`list`/`lookup`): same decryption key; when Chrome is running, copy `Login Data` to a temp file first (SQLite WAL lock).

### P3.3 Native typing mode

`browser_act action=type` gains `mode: "insert"|"native"` (default `insert`). `native` dispatches `Input.dispatchKeyEvent` `rawKeyDown`+`char` per rune instead of `Input.insertText`, so Chrome’s form heuristics — including password save/update bubbles — fire as they do for a human. The password-reset flow in skills becomes: type new password natively into both fields → submit → Chrome offers “Update password?” → `browser_credentials store` (or the human accepts the bubble). `mode=native` is also what `fill` uses under the hood.

### P3.4 Security delta to §5

- The managed profile’s vault becomes agent-writable **only** behind the `credential_write` confirm; system/attach profiles stay read-refused.
- Secrets in flight: harness-process memory only. Never a tool arg value in a result, never in `tool_log`, never in sinks (registry scrub covers results; sinks mirror results).
- New risk: agent stores attacker-chosen origin (typosquat) → confirm card shows the exact origin string; `store` refuses origins that are public suffixes (`com`, `co.uk`).

## Alternatives considered

| Alternative | Why not as the v1 design |
|-------------|--------------------------|
| Stay peer-only (`computer_browser_*`) | Requires a bound peer; harness-local `localhost` and this machine’s Chrome stay unreachable. Keep peer tools; add local ones. |
| Playwright MCP | Extra Node runtime; MCP hop; ephemeral contexts unless carefully given a user-data-dir. Cookie/login story still needs a persistent profile and human Google login. |
| chrome-devtools-mcp | Strong CDP coverage; still an MCP sidecar. `--autoConnect` needs Chrome 144 inspect + a click per WebSocket. Fine as a later attach backend, heavy as the only path. |
| Puppeteer | Same Node weight as Playwright; no durable Marble config/UI. |
| Extension bridge / Playwright MCP extension mode | Couples to an installed extension and the daily browser; update and permission churn; weaker process isolation. |
| Chrome 144 `chrome://inspect` authorized debugging | Best way to inherit the **running daily** profile, with explicit Allow. Consent per connection and “controlled by automated test software” banner make it a P2 attach mode, not the default unattended profile. |
| Copy daily profile into `--user-data-dir` | Chrome 136+ encryption makes the copy fail to restore cookies. Rejected. |
| Agent types Google password in headless Chrome | Google blocks automated/embedded sign-in; stores secrets in the transcript. Rejected. |

## Open questions

1. Should P0 default `headless` be `false` (this ADR) even on a headless server, or refuse to enable until a display is present?
2. Is a 10-minute handoff timeout right, or should Accept wait until the operator dismisses with no timer?
3. May `kind: system` profiles exist in v1 config (launch refused, attach later), or should Settings hide them until P2?
4. Keep managed Chrome alive across harness restart, or always stop processes the harness started?
5. Empty `allowed_origins` (any https) vs a default allowlist of localhost + operator-edited hosts?

## Changelog

| Date | Note |
|------|------|
| 2026-12-27 | **Proposed** — first-class local Chrome/CDP tools; persistent non-default profile; human Google login handoff; `$MEMORY/browser.json` + Settings → Browser; split `browser_*` tools sharing peer act vocabulary and ADR-0022 rails; loopback CDP; P0–P2. |
| 2026-12-27 | **Accepted** — P0, P1, and P2 implemented: shared `browser.Driver`, peer snapshot/act/auth-wall reuse, `chrome://inspect` attach, attach-mode handoff without relaunch. |
| 2026-12-27 | Settings → Browser: per-profile **Log out** (`POST` action `logout`) and default-profile switcher (`PUT` `{default_profile}`); session override shown and wins over the default. |
| 2026-12-28 | Popup tabs first-class (v0.4.51): `window.open` targets auto-activate; `browser_tabs activate=`; `tab=` pinning on snapshot/act/open; per-session active-tab state. |
| 2026-12-28 | **P3 proposed** — `browser_credentials` (list/lookup/fill/store, confirm-gated writes, transcript-safe secrets), vault write paths, native typing mode for Chrome capture heuristics. Motivated by MyTime reset not syncing to the vault. |
| 2026-12-28 | **P3 implemented** — `browser_credentials` tool; `vault.go` Login Data backend (keyring/peanuts OSCrypt, `scheme=1` PASSWORD_FORM upserts, temp-copy reads while Chrome runs); `Manager.Shutdown` + restart around writes; native typing (`mode:"native"`); `RedactPasswordArgs` wired into loop/tool_log/results. The CDP password-manager path is a probe that falls through to the SQLite write (WebUI add via CDP unreliable). |
