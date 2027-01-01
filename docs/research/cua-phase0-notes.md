# Phase 0 field notes — measured on rinux, 2026-12-28 ~23:50

Read this before touching code. These are measured facts, not the eval doc's guesses.

## Topology (surprise, and it simplifies everything)

**The harness host IS rinux.** `hostname` = rinux, and the peer connects to
localhost. So `computer_exec` on the peer and `shell_execute` locally are the
same machine. Do not build NAT-traversal theories; the interesting integration
question is purely "how does an a11y tier sit behind the peer's action kinds."

## Machine

- Ubuntu 22.04.5 LTS, x86_64
- GNOME on **native Wayland** (`XDG_SESSION_TYPE=wayland`, `WAYLAND_DISPLAY=wayland-0`,
  `XDG_CURRENT_DESKTOP=ubuntu:GNOME`), XWayland also present (`DISPLAY=:0`)
- Session type `wayland`, Active=yes, Remote=no
- go1.27.0, cargo/rustc 1.98.0 available if a source build is ever needed
- `xdotool` at ~/.local/bin; no grim/wl-clipboard

## AT-SPI state (pre-existing, we did not enable it)

- `at-spi2-core` 2.44.0-3, `libatk-adaptor` 2.38.0, `libatk-bridge2.0-0` 2.38.0 installed
- `org.a11y.Bus.GetAddress` answers: `unix:path=/run/user/1000/at-spi/bus`
- `gsettings org.gnome.desktop.interface toolkit-accessibility` = **false**
  (bus is up; the GNOME master switch is off. Chromium may still need the
  `org.a11y.Status` IsEnabled trick — see eval doc §4.)

## cua-driver install (done, verified)

- Release tag `cua-driver-rs-v0.87.0` is the ONLY driver release in the repo;
  everything else is lume/cua-spaces/cua-sdk. No install script
  (https://cua.ai/install-driver.sh → 404). Install = download tarball.
- Asset used: `cua-driver-rs-0.87.0-linux-x86_64.tar.gz`
  sha256 `2191da762f42c2a311304464a552bf8f375370b53d26602a60aab19828d68d88` (verified)
- Contents: `cua-driver` binary, `libcua_driver_sdk.so`,
  `cua_driver_node_runtime.node`, `cua_driver_abi.h`, and **`wayland-helper/`**
  containing `install.sh` + `winrects@cua` (a GNOME shell extension for window
  rects — likely needed for accurate per-window capture on GNOME Wayland).
- Installed to `~/.local/bin/cua-driver` (plus the .so alongside it).
- `cua-driver --version` → `cua-driver 0.87.0`

## `cua-driver doctor` output (all green)

- display server: **native Wayland**; suggests `CUA_DRIVER_RS_ENABLE_WAYLAND=0`
  to force X11 routes
- Wayland windows: **19 top-level windows** enumerated
- AT-SPI: `org.a11y.Bus` reachable via session bus
- Browser: "existing-profile grant: daemon not running" — needs
  `--grant existing-profile` on `mcp`/`serve`, or `cua-driver grant existing-profile`
- Chromium binaries found: `/opt/google/chrome/google-chrome`
- DevToolsActivePort: none (our Chrome was launched by Marble's browser_ensure
  with `--remote-debugging-address=127.0.0.1` on a non-default user-data-dir
  `/home/russell/.marble/browser/profiles/marble`)

## Daemon

- `cua-driver serve` starts fine; socket `~/.cache/cua-driver/cua-driver.sock`,
  pid recorded, `permission mode: standard (built_in_default)`,
  `authorization host: unavailable`
- `cua-driver call list_apps '{}'` works but returns EVERY PROCESS as an "app"
  (systemd, kthreadd, rcu_gp …) with empty `windows: []`. Needs filtering.
- `cua-driver call list_windows '{}'` works and is the useful one: returns
  `{app_name, bounds{x,y,w,h}, pid, title, window_id, is_on_screen, z_index:null}`.
  gnome-shell root window is 2560x1440. z_index is null on this backend.

## Chrome right now

One Chrome running, Marble-managed profile, pid family rooted at 367836.
It is the browser that already has the order.online checkout tab open.

## The target

Capture the **Google Pay / PaymentRequest sheet** that Chrome raises when the
order.online checkout's Google Pay button is activated. That sheet is Chrome
Views UI, not DOM: invisible to CDP `Accessibility.getFullAXTree`, invisible to
`Page.captureScreenshot`. Proving cua-driver can see it via AT-SPI is the whole
point of the spike.

Checkout URL (cart still live as of these notes):
`https://order.online/business/236864/checkout/565f1c7b-16a5-46f2-b484-da4056da8d51`
The Google Pay button carries `aria-label="Set Default"` — it may only select
the method; the real PaymentRequest may fire on "Place Pickup Order". Test both.

## Branches

- marble: `cua-a11y-experiment` (from main @ 4d5cda0)
- marble-desktop-peer: `cua-a11y-experiment` (from main @ 78ba9f2)

## Standing constraints

- Peer releases are `CGO_ENABLED=0`. Prefer shelling out to `cua-driver call`
  over cgo/SDK embedding.
- Peer action queue is depth 1, default deadline 120s, clamped at 5 min.
- Protocol is v2; caps are {browser, desktop, confirm, exec, lock, region}.
  New cap would be `a11y`.
- Never expose `clipboard_read`/`clipboard_write`/`kill_app`/`launch_app` through
  peer actions.
- Do NOT install `cua-perception` (AGPL).
