# Cua Driver vs marble-peer: integration evaluation

| Field | Value |
|-------|--------|
| **Date** | 2026-12-28 |
| **Status** | Research note, not an ADR |
| **Scope** | Whether Marble should drive [Cua Driver](https://github.com/trycua/cua) (`cua-driver`) and how that would sit on the existing marble-peer architecture |
| **Marble sources** | `adr/0020-marble-peer.md`, `adr/0021-marble-desktop-peer.md`, `adr/computer-use-remote-desktop.html`, `docs/peer-protocol.md`, `internal/peerhub/hub.go`, `internal/tools/computer.go`, `internal/tools/specs.go`, `internal/shellpolicy/policy.go` |
| **Peer sources** | `marble-desktop-peer` `README.md`, `internal/queue/queue.go`, `internal/desktop/*.go`, `internal/autostart/*`, `cmd/marble-peer/main.go`, `internal/protocol/protocol.go` |

This note is grounded in the current trees, not the July 2026 ADRs. ADR-0020/0021 still describe robotgo and Playwright. The peer that actually ships uses OS tools and CDP (`internal/desktop/desktop.go` package comment: Linux `xdotool`/`grim`, macOS `screencapture` + Swift `CGEvent` helper, Windows GDI + `SendInput`). Caps on the wire are no longer the ADR triple `{browser, desktop, confirm}`.

---

## 1. What cua-driver is, mechanically

Cua Driver is a **local desktop executor**, not a remote-hands product. The harness owns the model loop; the driver turns one proposed step into an observation or an action on the machine it is running on ([How Cua Driver works](https://cua.ai/docs/cua-driver/concepts/how-cua-driver-works)).

It exposes four surfaces of the same Rust runtime ([cua-driver README](https://github.com/trycua/cua/blob/main/libs/cua-driver/README.md), [CLI reference](https://cua.ai/docs/cua-driver/reference/cli)):

- **MCP over stdio:** `cua-driver mcp`. Default packed tools are `apps`, `browser`, and `computer`. `--legacy-mcp` exposes the full registry (`list_apps`, `get_window_state`, `click`, `type_text`, …).
- **CLI:** every MCP tool is also a subcommand, or `cua-driver call <tool> '<json>'` against a running daemon.
- **Daemon:** `cua-driver serve` holds permissions, sessions, element caches, and browser bindings. Socket or named pipe, **same user only**. Cua “opens no network port” ([How Cua Driver works](https://cua.ai/docs/cua-driver/concepts/how-cua-driver-works)).
- **SDK:** `CuaDriver.create()` embeds the runtime. Irrelevant to Marble unless the peer embeds it.

On macOS, `cua-driver mcp` proxies to `CuaDriver.app` so Accessibility and Screen Recording grants stick to bundle id `com.trycua.driver`. On Windows and Linux, bare `cua-driver mcp` owns the runtime and exits on stdin EOF. Windows Session 0 (SSH, services) cannot see the interactive desktop; a daemon in the user session does the work ([Windows write-up](https://cua.ai/blog/inside-windows-computer-use)).

### Per-platform backends

| OS | Semantic route | Background input / capture | Hard limits |
|----|----------------|----------------------------|-------------|
| **macOS** | Accessibility (`AXPerformAction`) | SkyLight `SLEventPostToPid`, `SLPSPostEventRecordTo` (focus without raise), ScreenCaptureKit per window | TCC: Accessibility + Screen Recording. Off-Space SwiftUI trees vanish. Canvas apps (Blender, games) still need a brief foreground activation. Chromium right-click on web content is coerced to left-click. ([macOS internals](https://cua.ai/blog/inside-macos-window-internals)) |
| **Windows** | UI Automation (`InvokePattern`, etc.); MSAA fallback for VCL/SAL | Default background: UIA + `PostMessage` to the HWND. `SendInput` is the **foreground** rung (`delivery_mode:"foreground"`), with a brief `SetForegroundWindow` swap | Daemon must run in the interactive session. UIPI: lower integrity cannot inject into elevated apps. Chromium coordinate clicks and some GTK/WPF/VCL paths refuse background delivery. ([Windows write-up](https://cua.ai/blog/inside-windows-computer-use), [WINDOWS.md](https://github.com/trycua/cua/blob/main/libs/cua-driver/rust/Skills/cua-driver/WINDOWS.md)) |
| **Linux X11** | AT-SPI 2 over D-Bus | Window-addressed X11 capture; XTEST for keys (XSendEvent fallback) | Some toolkits reject synthetic background events. Chromium/Electron trees stay empty until the session advertises an assistive technology (`org.a11y.Status`). ([Linux write-up](https://cua.ai/blog/inside-linux-computer-use)) |
| **Linux Wayland** | AT-SPI | Compositor-specific discovery/capture; raw input to an unfocused window generally refuses | June 2026: X11/XWayland supported, native Wayland preview behind `CUA_DRIVER_RS_ENABLE_WAYLAND=1`. Current [platform support](https://cua.ai/docs/cua-driver/concepts/platform-support) turns native Wayland on by default for Hyprland, GNOME, KDE, Sway, niri, with compositor limits. Raw background keys still refuse on standard Wayland. |

The “Windows = UIA + SendInput” shorthand is wrong for current Cua. SendInput is the expensive rung, not the default.

### Action ladder and verification

Computer-Use 2.0 states the ladder in one paragraph: accessibility action first; pixel click if the tree is sparse or the target is a canvas; raise the window only after those fail, then restore prior focus. After each action the driver reports whether the effect was **confirmed**, **unverifiable**, or **likely a no-op** ([Computer-Use 2.0](https://cua.ai/blog/computer-use-2-ai-engineer-worlds-fair)).

Current docs refine the same contract ([How Cua Driver works](https://cua.ai/docs/cua-driver/concepts/how-cua-driver-works)):

1. Element, background (`element_token`).
2. Pixel, background (`x,y` from that window’s screenshot).
3. Page (CDP browser tools).
4. Foreground (`delivery_mode:"foreground"`).

Result fields: `effect` ∈ `{confirmed, unverifiable, suspected_noop, partial, refused}`; `verified: true` only for accessibility read-back; `escalation` names the next rung. A delivered event is not an applied change: Electron and web content can echo a write they did not apply.

Observation is window-scoped. `get_window_state(pid, window_id)` returns the tree and a screenshot together. `get_desktop_state` is the whole primary display, foreground-only for desktop-scope input.

### Permissions, license, maintenance, limits

- **macOS 14+:** Accessibility and Screen Recording on `CuaDriver.app`. MDM can pre-approve Accessibility; Screen Recording still needs a user toggle ([Quickstart](https://cua.ai/docs/cua-driver/quickstart)).
- **Windows:** interactive session; no TCC analogue for UIA. Autostart daemon may run at High integrity.
- **Linux:** `at-spi2-core`; GNOME often needs `toolkit-accessibility`. No permission dialog.
- **Cua’s own permission modes** (`standard` / `bounded` / `unrestricted`) sit *inside* the driver process ([Set permissions](https://cua.ai/docs/cua-driver/guides/permissions)). They do not replace Marble pairing, lock, or `computer_confirm`.
- **License:** Cua Driver is MIT ([repo README](https://github.com/trycua/cua/blob/main/README.md), [GitHub API](https://api.github.com/repos/trycua/cua)). Optional `cua-perception` is **not** MIT: OmniParser detector is AGPL-3.0-only. Do not ship that extension through Marble.
- **Maintenance (as of 2026-12-28):** repo not archived, last push the same day, ~37.3k stars, MIT, ~1070 open issues. Driver 0.8 declared Windows and Linux stable on the same Rust interface as macOS ([Computer-Use 2.0](https://cua.ai/blog/computer-use-2-ai-engineer-worlds-fair)). This is a live dependency, not a frozen library.
- **Known limits Cua itself documents:** Chromium trees off until a11y is announced; Wayland raw background input; Windows Chromium background gestures; macOS canvas apps; Session 0; perception is frozen and AGPL. `clipboard_read` / `clipboard_write` exist on the MCP surface and are a credential path Marble currently refuses on the peer (ADR-0021: no unrestricted clipboard read).

Cua also has browser CDP tools (`browser_prepare`, `browser_cdp`). Attaching to a logged-in Chromium profile needs an explicit grant. That overlaps Marble’s mirror-profile CDP path and should stay unused in any Marble integration.

---

## 2. Honest comparison with marble-peer

### What the peer actually is today

The peer **dials the harness**. `link.go` uses `websocket.Dialer` to `GET /api/computers/ws`. That is outbound-only and NAT-traversing, matching ADR-0020 KD8 and `docs/peer-protocol.md`. The harness never needs a route into the home PC.

The wire is request/response envelopes (`action` → `result` / `confirm_result`), not a stream. `peer_protocol_version` is **2** (`internal/peerhub/hub.go`, peer `internal/protocol/protocol.go`): v2 adds the multi-harness lock. v1 peers still interoperate. Actions carry `deadline_ms`; default **120s**, peer and hub clamp at **5 minutes** (`hub.go` `CallWithID`, `link.go` `handleAction`).

Serialization is real. `internal/queue/queue.go` is depth 1: a second `Run` returns `peer busy (action queue depth 1)`. Cancel plus a 5s abandon releases a wedged handler. `handleAction` runs the executor on that queue.

Caps advertised in `app.go` `caps()`:

```text
{browser, desktop, confirm, exec, lock, region}
```

`confirm` is always true. `exec` is always true. `lock` is always true. `region` follows desktop availability. The ADR triple is the historical core, not the current advertisement.

Desktop is screenshot + image-space coordinates. `computer_desktop_act` accepts `click|type|key` only (`specs.go`). Harness refuses a click unless `computer_screenshot` ran in the last 90s (`computer.go` `desktopClickNeedsScreenshot`). Click/type/key return an atomic post-action JPEG in the same queue slot. Pixel-hash `ui_unchanged` and `focus_changed` / `expect_app` are the verification story (peer CHANGELOG v0.2.7). Linux input is still foreground `xdotool` (or `ydotool`). macOS uses a compiled Swift helper. Windows uses `SendInput`. All of that steals or depends on the real pointer and frontmost window.

Browser is a **CDP mirror profile**, not the daily Chrome data dir. Chrome 136+ will not open a debug port on the default profile. Peer copies cookies into `~/.marble-peer/chrome-user-mirror` and launches that (`README.md`, `computer_browser_ensure`). Agent tools: tabs, open, snapshot, act (`click_button`, `click_text`, …).

`computer_confirm` parks a 120s human gate on the peer mini-UI **and** the harness `/confirm/{id}` page (`computer.go`, `hub.go` `PendingConfirm`). Default deny.

`internal/shellpolicy/policy.go` gates **`shell_execute` on the harness host**. It does not apply to `computer_exec`. Peer shell is a separate, always-on cap. Any “just shell out to cua-driver” plan inherits that: deny-lists for `sudo`/`rm -rf /` on the harness do not constrain the peer.

Autostart is user-level: Linux systemd `--user` + session wrapper (`internal/autostart/linux.go`), macOS `MarblePeer.app` + LaunchAgent because `screencapture` needs a LaunchServices identity (`darwin.go`), Windows Startup folder.

### Where the peer is stronger

- **Own protocol and release cadence.** Harness and peer ship independently. Caps negotiation already exists (`exec`, `lock`, `region` landed without a flag day).
- **NAT traversal and pairing.** Mutual H/P codes, grant enrollment (ADR-0036), device token, revoke. Cua has none of this: it is a local socket.
- **Trust UX.** Tray Stop, Clear lock, mini-UI confirm, 120s deny. Cua’s `standard` mode runs observation and input **without prompts**.
- **Browser mirror profile.** Logged-in commerce/admin is the original Marble job. Cua’s CDP path is a second browser stack with a different grant model.
- **Confirm gates and anti-thrash.** `computer_confirm`, escalate lock, near-duplicate click/type bans (`thrash.go`). Cua reports `suspected_noop`; it does not ask a human.
- **One Go binary, three desktops, no extra daemon.** Operators already install `marble-peer`. Adding Cua means a second signed identity on macOS, a second autostart, a second permission story.

### Where Cua is stronger

- **Structured grounding.** Role, name, `element_token`, bounds. Marble’s desktop path is “look at a 1280-edge JPEG and guess pixels.” Region capture exists because that guess fails on small targets (`docs/peer-protocol.md` Region capture).
- **Background execution.** Default delivery does not move the physical pointer or raise the window, when the OS and app allow it. marble-peer’s click path is the opposite: it *is* the user’s pointer.
- **Action-effect verification.** `confirmed` via a11y read-back beats `ui_unchanged` pixel hashes. Marble already learned that identical screenshots are a weak “did it land?” signal (`peer-gui-loop-report`).
- **No per-step vision tax** when the tree is enough. `--text-only` exists for models that cannot take images. Marble desktop use currently *requires* vision (`cap_images`) for clicks.
- **Window-level capture.** Occluded windows can still be read on several backends. Peer screenshots the primary display, including whatever the operator is looking at.

Cua does not replace the peer. It replaces the **desktop executor** behind the peer. Browser CDP, pairing, lock, confirm, and the WebSocket stay Marble’s.

The July 2026 research HTML already named this split: Mode A CDP for the user’s browser, Mode B desktop for OS dialogs and native apps (`adr/computer-use-remote-desktop.html`). Cua is a Mode B executor. Using it as a Mode A replacement would throw away the mirror-profile work.

---

## 3. Integration options

Protocol implications that apply to every option except (d):

- **Caps.** A new `a11y` (or `cua`) flag is the same pattern as `exec` / `region`. Old harnesses ignore unknown JSON fields; new harnesses must fail closed if the tool needs the cap and the peer omitted it (`computer.go` already does this for `region`).
- **Depth-1 queue vs AX sessions.** Cua sessions idle out at **five minutes**; element tokens die with the snapshot. Marble actions are one-shot, 120s default. That fits if each peer action is `snapshot` or `press` and the **peer** holds the Cua session across actions. It does **not** fit a streaming AX session on the WebSocket. Keep one-shot envelopes. Store `pid` / `window_id` / last snapshot id on the peer, not in the model’s long-term memory.
- **Deadlines.** A full `get_window_state` on Chrome can be slow. 120s is enough if the peer truncates the tree. Unbounded walks already wedged the queue (`osascript` entire-contents, CHANGELOG v0.2.6). Cap nodes and bytes.
- **Streaming.** Do not add a new envelope type for live window watches. Cua’s `mcp --pid` live session is a local optimization, not a Marble wire feature.

### (a) Harness-side MCP client to a local cua-driver

Marble already loads MCP servers from `$MEMORY/mcp.json` (stdio or HTTP) on the **harness host**. Tools appear as `mcp_<server>_<tool>`.

**Effort:** hours if the harness and the desktop are the same machine. **Risk:** high, and the topology is wrong.

Cua’s MCP is local stdio or a same-user socket. It does not traverse NAT. A harness on another host cannot see the operator’s Mac. Registering `cua-driver mcp` in harness `mcp.json` only works for the rare “harness *is* the desktop” install, and even then:

- Tools bypass `computer_bind`, the peer lock, the depth-1 queue, `computer_confirm`, and screenshot staging.
- `standard` mode will click and type with no Marble gate.
- Transcript still fills with whatever the MCP tool returns, including trees.
- Two computer-use surfaces (`computer_*` and `mcp_cua-driver_*`) will confuse the model.

**Verdict:** reject as a product path. Acceptable only as a throwaway lab on the harness box, never as the remote-hands design.

A cousin of (a) is `computer_exec cua-driver call …`. That *does* traverse the peer, with no protocol change. It also dumps unbounded JSON into the tool result, skips confirm, and lets the model pass arbitrary `cua-driver` arguments including `clipboard_read`. Use it only inside the day-scale experiment in §5, with a fixed command allowlist if it lasts longer than a day.

### (b) Peer embeds or shells out to cua-driver; new action kinds + cap

Peer stays the hands. On desktop actions that opt in, the peer talks to a local `cua-driver serve` (socket) or runs `cua-driver call`. New kinds, for example:

| Kind | Maps to | Result |
|------|---------|--------|
| `ax_snapshot` | `list_windows` + `get_window_state` with `include_screenshot: false` | truncated tree text + `{pid, window_id, snapshot_id}` |
| `ax_press` | `click` with `element_token` | `effect`, `verified`, optional post screenshot |
| `ax_type` | `type_text` / `set_value` | same |

Advertise `caps.a11y`. Keep `computer_screenshot` / `computer_desktop_act` as the fallback ladder. Keep CDP browser tools. Keep confirm.

**Effort:** peer 1–2 weeks for a Linux-first slice (install detection, truncation, queue, doctor); harness a few days (caps, tool text, fail closed). macOS needs a second TCC identity (`CuaDriver.app` *and* `MarblePeer.app`) or an embedding story Cua documents as non-trivial. Windows needs the interactive-session daemon, same constraint the peer already has.

**Risk:** medium. Dependency on a fast-moving MIT binary. Process supervision. Token staleness. Tree size. Double permission prompts. Shelling out is simpler than embedding the SDK and matches the peer’s current “no CGO, call OS tools” style (`CGO_ENABLED=0` release builds).

**Protocol:** stay on v2 envelopes. New kinds are additive. Do not bump to v3 unless the result shape cannot fit `text` + `meta`. Put `effect` / `verified` / `element_token` in `meta`. Depth-1 stays: one AX call occupies the same slot as a click.

**Verdict:** this is the right shape if the §5 experiment shows native-app tasks that pixels cannot finish.

### (c) Peer reimplements the a11y tier in Go

Linux: AT-SPI via D-Bus. Windows: UIA via COM. macOS: `AXUIElement` via cgo or a Swift helper (the peer already compiles Swift for CGEvent).

**Effort:** months, then permanent platform tax. Cua’s own blogs are a catalog of the traps: Chromium trees off until a11y is announced; SAL/VCL UIA hangs; SkyLight for background clicks; Wayland per compositor; Session 0. Marble would re-learn all of that.

**Risk:** high. cgo on macOS/Windows fights the current `CGO_ENABLED=0` peer release. Linux D-Bus is the only slice that stays in pure Go with a maintained library, and even that is not “walk the tree.”

**Verdict:** do not start here. Revisit only if Cua’s license, maintenance, or TCC identity becomes unacceptable *and* the experiment proved a11y is worth owning.

### (d) Status quo

Keep screenshot + coordinate desktop, CDP mirror, confirm, lock, region capture, focus guards.

**Effort:** zero. **Risk:** continued pixel thrash on native apps, focus steal, vision cost, Wayland input gaps. Acceptable for browser-heavy work, which is still the majority of `computer_*` use.

**Verdict:** correct default until the experiment fails or succeeds. Do not rip out the pixel path; Cua itself falls back to pixels and foreground.

---

## 4. Security analysis

### The tree is an attack surface the screenshot never shows

A JPEG shows painted pixels. An accessibility tree includes off-screen nodes, `aria-hidden` labels, password-adjacent values, and text that CSS never painted. A page or app can put instructions in those nodes. The model reads them. The operator looking at the Marble screenshot attachment does not.

That is ordinary prompt injection with a larger corpus. Marble already treats page text as untrusted (`computer_browser_snapshot` annotations, bot-wall steering). An AX dump is the same class of input, with more hidden bytes.

### Windows UIA is already malware tradecraft

Akamai showed UIA can read control values, invoke buttons, and rewrite browser chrome, and that the EDR products they tested did not treat it as malicious because the framework is doing its job ([Teaching an Old Framework New Tricks](https://www.akamai.com/blog/security-research/windows-ui-automation-attack-technique-evades-edr), Dec 2024). Coyote later used UIA in the wild to parse browser UI and match banking sites ([Coyote in the Wild](https://www.akamai.com/blog/security-research/active-exploitation-coyote-malware-first-ui-automation-abuse-in-the-wild), Jul 2025). Giving an agent UIA is giving it the same primitive. Marble’s confirm gate and pairing are the controls; Cua’s default `standard` mode is not.

### Linux AT-SPI has no TCC-style gate

AT-SPI 2 is a per-user accessibility bus. The session bus admits the owning uid (and the accessibility bus historically admitted root). There is no “Allow accessibility for this app?” dialog. Any process running as the desktop user can walk every registered app, read names and values, and invoke actions, once the bus is up ([Screen Readers – Out of Sight, but in the TCB](https://doi.org/10.18420/fgbs2025h-03); [A11y Attacks](https://www.researchgate.net/publication/281784398_A11y_Attacks_Exploiting_Accessibility_in_Operating_Systems)). Cua’s Linux installer *turns the bus on* and sets `org.a11y.Status` so Chromium builds a tree ([Linux write-up](https://cua.ai/blog/inside-linux-computer-use)). That is required for the feature and it widens what every other same-uid process can see.

Chromium [issue 513770209](https://issues.chromium.org/issues/513770209) (“Screen-Reader Spoofing leads to Browser Attack Surface Expansion on Linux”, May 2026) showed a compromised renderer can spoof Orca via `/proc` cmdline and force `AXMode::kScreenReader` process-wide. Chromium closed it **working as intended**: “Any client can turn on these a11y features. … A11y apis are open.” That is the Linux contract. Enabling AT-SPI for an agent is enabling it for the session.

macOS is the exception: Accessibility is a TCC grant. That is a real gate, and it is also a second identity to manage if Cua and Marble Peer are different apps.

### Turn sinks: what actually leaves the box

`internal/sink/manager.go` mirrors **finished turns** to Orb, Slack, ntfy, Discord, webhook, or stdout (ADR-0028, `manage_sinks`). It buffers the **assistant** message. Tool-only turns are skipped unless the turn is an error. Raw tool JSON is not the sink payload.

That is not a safety proof. An AX tree in the model context becomes sink content as soon as the assistant quotes it: window titles, message bodies, account names, hidden-node injection text, a password field the tree exposed. Screenshots are chat attachments on the harness; sink formats vary, but the assistant summary is what Slack and ntfy see. Session history on disk still holds the full tool result either way.

Rule: **an AX tree in context is in the sinks** once the model talks about it. Truncate trees on the peer. Strip values with password roles. Do not put `clipboard_read` on any Marble-facing Cua path. Treat `ax_snapshot` text like `browser_snapshot` text: untrusted, size-capped, never echoed wholesale into the assistant reply if a sink is on.

### Other Cua-specific hazards

- `kill_app`, `clipboard_*`, `launch_app`, `browser_cdp`, `set_config` must not be reachable from Marble tools.
- Cua `standard` mode allows input with no prompt. Marble must keep `computer_confirm` for money/auth and must not treat Cua `effect: confirmed` as human approval.
- Peer `computer_exec` is not covered by `shellpolicy`. A Cua experiment that uses exec must not become a permanent “run any cua-driver tool” back door.
- Two macOS TCC clients double the chance of a stale grant after upgrade. Peer README already documents that ad-hoc signing resets Marble Peer’s grants.

---

## 5. Recommendation and phased plan

**Do not replace marble-peer with cua-driver. Do not point harness MCP at Cua. Do not rewrite AT-SPI/UIA/AX in Go.**

Keep the peer as the remote-hands process: dial-out WebSocket, pairing, lock, depth-1 queue, confirm, CDP mirror, pixel fallback. If a11y earns its keep, add it **behind the peer** as option (b), Linux first, new kinds, new cap, same envelopes.

Pixel desktop stays. Cua’s own ladder ends in pixels and foreground. Marble’s browser path stays CDP.

### Phase 0 — one-day experiment (no protocol change)

On a Linux X11 (or XWayland) machine that already runs `marble-peer`, with `at-spi2-core` installed:

1. Install `cua-driver`, `cua-driver serve`, `cua-driver doctor`.
2. From the harness, `computer_exec` a **fixed** command, not a model-chosen argv:

   `cua-driver call get_window_state '{"pid":…,"window_id":…,"include_screenshot":false}'`

   Target a native app the pixel path is bad at (file manager, calculator, a GTK settings panel). Also snapshot Chrome **without** treating Cua as the browser driver.
3. Record: wall time vs 120s deadline; tree byte size; whether password or off-screen nodes appear; whether a hidden instruction in a local HTML file shows up in the tree and not in `computer_screenshot`; whether `click` with `element_token` lands without moving the physical pointer.
4. Do **not** add `cua-driver` to harness `mcp.json`. Do **not** leave the exec path as a documented agent recipe.

Success: tree is usable, bounded, and the press hits a control the JPEG click misses. Failure: empty Chromium trees, Wayland refusals, or multi-hundred-KB dumps. Either result is enough to stop or to start Phase 1.

### Phase 1 — peer Linux slice (option b)

- Detect `cua-driver` in `doctor`; `caps.a11y` only when the daemon answers.
- Implement `ax_snapshot` / `ax_press` on the depth-1 queue, 120s deadline, hard truncate (node count and bytes), password-role redaction.
- Harness: fail closed without the cap; tool text tells the model to snapshot, press by token, fall back to screenshot+click; keep `computer_confirm`.
- Deny Cua tools outside the allowlist.
- Protocol stays v2. No streaming.

### Phase 2 — Windows, then macOS

Windows next: UIA is the high-value native-app case, and the peer already solved Session 0 with a desktop worker. macOS last: second TCC identity, SkyLight private API inside someone else’s binary, MarblePeer.app already owns Screen Recording. If macOS embedding cannot share Marble Peer’s TCC identity, ship macOS a11y later or not at all.

### Phase 3 — only if Cua is the wrong dependency

Reconsider (c) for Linux AT-SPI only. Leave macOS SkyLight and Windows UIA routing to Cua or to the pixel path.

### What not to do

- Do not install `cua-perception` (AGPL detector).
- Do not let Cua attach to the daily Chrome profile; Marble’s mirror exists because Chrome 136+ blocked that.
- Do not raise the queue depth for “AX sessions.”
- Do not treat Cua verification as a substitute for `computer_confirm`.

The smallest useful experiment is Phase 0: one Linux peer, one native window, `computer_exec` of a fixed `get_window_state`, compare the tree to the screenshot already in the transcript. That answers the only question that matters before any protocol work: does structured grounding beat the pixel loop on the machines Marble already drives?

---

## Sources

- Cua repo: https://github.com/trycua/cua
- Cua Driver README: https://github.com/trycua/cua/blob/main/libs/cua-driver/README.md
- How Cua Driver works: https://cua.ai/docs/cua-driver/concepts/how-cua-driver-works
- Platform support: https://cua.ai/docs/cua-driver/concepts/platform-support
- MCP tools: https://cua.ai/docs/cua-driver/reference/mcp-tools
- CLI: https://cua.ai/docs/cua-driver/reference/cli
- Permissions: https://cua.ai/docs/cua-driver/guides/permissions
- Quickstart: https://cua.ai/docs/cua-driver/quickstart
- Inside macOS window internals: https://cua.ai/blog/inside-macos-window-internals
- Inside Windows computer-use: https://cua.ai/blog/inside-windows-computer-use
- Inside Linux computer-use: https://cua.ai/blog/inside-linux-computer-use
- Computer-Use 2.0: https://cua.ai/blog/computer-use-2-ai-engineer-worlds-fair
- WINDOWS.md: https://github.com/trycua/cua/blob/main/libs/cua-driver/rust/Skills/cua-driver/WINDOWS.md
- Akamai UIA abuse: https://www.akamai.com/blog/security-research/windows-ui-automation-attack-technique-evades-edr
- Akamai Coyote UIA: https://www.akamai.com/blog/security-research/active-exploitation-coyote-malware-first-ui-automation-abuse-in-the-wild
- Chromium 513770209: https://issues.chromium.org/issues/513770209
- AT-SPI as shared session bus: https://doi.org/10.18420/fgbs2025h-03
- A11y Attacks (2014): https://www.researchgate.net/publication/281784398_A11y_Attacks_Exploiting_Accessibility_in_Operating_Systems
