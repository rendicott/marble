package tools

import "github.com/rendicott/marble/internal/model"

func allSpecs() []model.ToolSpec {
	return []model.ToolSpec{
		spec("file_read", "Read a text file under the workspace. offset/limit are 1-based line numbers. byte_offset resumes exactly where a truncated tool result said it cut (see next_offset in a '…[truncated; see spill]' marker); it must land on a UTF-8 boundary and limit still caps lines after it.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":        map[string]interface{}{"type": "string"},
					"offset":      map[string]interface{}{"type": "integer"},
					"limit":       map[string]interface{}{"type": "integer"},
					"byte_offset": map[string]interface{}{"type": "integer"},
				},
				"required": []string{"path"},
			}),
		spec("file_write", "Create or overwrite a text file under the workspace.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":    map[string]interface{}{"type": "string"},
					"content": map[string]interface{}{"type": "string"},
				},
				"required": []string{"path", "content"},
			}),
		spec("list_files", "List files and directories under a workspace path (shallow or recursive). Path may be relative to the workspace or absolute if it stays under the workspace root.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":      map[string]interface{}{"type": "string", "description": "Relative or absolute path under workspace (default \".\")"},
					"recursive": map[string]interface{}{"type": "boolean"},
				},
			}),
		spec("codebase_summary", "Project layout tree with file sizes under a workspace path.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":        map[string]interface{}{"type": "string"},
					"max_depth":   map[string]interface{}{"type": "integer"},
					"max_entries": map[string]interface{}{"type": "integer"},
				},
			}),
		spec("grep", "Regex search across workspace file contents; returns path, line number, context.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"pattern":          map[string]interface{}{"type": "string"},
					"path":             map[string]interface{}{"type": "string"},
					"glob":             map[string]interface{}{"type": "string"},
					"case_insensitive": map[string]interface{}{"type": "boolean"},
					"max_matches":      map[string]interface{}{"type": "integer"},
					"context_lines":    map[string]interface{}{"type": "integer"},
				},
				"required": []string{"pattern"},
			}),
		spec("glob", "Find files by recursive glob pattern (** supported) within the workspace.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"pattern":     map[string]interface{}{"type": "string"},
					"path":        map[string]interface{}{"type": "string"},
					"max_results": map[string]interface{}{"type": "integer"},
				},
				"required": []string{"pattern"},
			}),
		spec("edit_file", "Targeted text replacement in an existing file. Requires file_read on the same path earlier in this turn. Returns a unified diff of the change, so there is no need to re-read the file to verify. A byte-exact match is tried first; only on a miss does it retry through typography (curly quotes, dashes, nbsp, ellipsis) and then trimmed lines, and the reply says which tier matched. An ambiguous match is an error listing each candidate line — never a guess.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":        map[string]interface{}{"type": "string"},
					"old_string":  map[string]interface{}{"type": "string"},
					"new_string":  map[string]interface{}{"type": "string"},
					"replace_all": map[string]interface{}{"type": "boolean"},
				},
				"required": []string{"path", "old_string", "new_string"},
			}),
		spec("apply_patch", "Atomic multi-file edits (add/update/delete) with rollback on failure: if any hunk fails, every earlier hunk in the call is undone. update requires prior file_read. old_string updates get the same exact-then-normalized matching as edit_file and return unified diffs.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"edits": map[string]interface{}{
						"type": "array",
						"items": map[string]interface{}{
							"type": "object",
							"properties": map[string]interface{}{
								"op":         map[string]interface{}{"type": "string", "description": "add|update|delete"},
								"path":       map[string]interface{}{"type": "string"},
								"content":    map[string]interface{}{"type": "string"},
								"old_string": map[string]interface{}{"type": "string"},
								"new_string": map[string]interface{}{"type": "string"},
							},
						},
					},
				},
				"required": []string{"edits"},
			}),
		spec("ssh_exec", "Run a command on a remote host over SSH (remote server admin). Uses hosts already configured in ~/.ssh/config or keys. Args: host (required), command (required), user, port (default 22), timeout_sec, cwd (remote directory). Invokes ssh as argv — the remote command is not a local shell string, so reboot/shutdown/su on the remote host are allowed. Optional ssh_exec_hosts allowlist (empty = any). Returns JSON with stdout, stderr, exit_code. Prefer this over shell_execute ssh host '…'.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"host":        map[string]interface{}{"type": "string", "description": "Remote host name or IPv4 (^[A-Za-z0-9._-]+$); not a flag"},
					"command":     map[string]interface{}{"type": "string", "description": "Remote command; passed as one ssh argv element"},
					"user":        map[string]interface{}{"type": "string", "description": "Optional remote user (USER@HOST)"},
					"port":        map[string]interface{}{"type": "integer", "description": "SSH port (default 22)"},
					"timeout_sec": map[string]interface{}{"type": "integer"},
					"cwd":         map[string]interface{}{"type": "string", "description": "Optional remote working directory"},
				},
				"required": []string{"host", "command"},
			}),
		spec("shell_execute", "Run a shell command on THIS HARNESS HOST, in the workspace (policy-enforced). Does NOT run on any bound computer_* peer — a peer path like C:\\Users\\... means nothing here. For a command on the bound peer machine, use computer_exec. For a command on a remote SSH host, use ssh_exec. Default timeout 60s, max 300s (use start_background_task for longer jobs). Settings → Secrets are in the environment as $NAME; values are masked in output.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"command":     map[string]interface{}{"type": "string"},
					"cwd":         map[string]interface{}{"type": "string"},
					"timeout_sec": map[string]interface{}{"type": "integer"},
				},
				"required": []string{"command"},
			}),
		spec("start_background_task", "Start a long-running command on this harness host (no 300s cap); returns task_id. Settings → Secrets are in its environment as $NAME.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"command": map[string]interface{}{"type": "string"},
					"cwd":     map[string]interface{}{"type": "string"},
					"label":   map[string]interface{}{"type": "string"},
				},
				"required": []string{"command"},
			}),
		spec("kill_background_task", "Kill a background task (SIGTERM, or force SIGKILL).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"task_id": map[string]interface{}{"type": "string"},
					"signal":  map[string]interface{}{"type": "string", "description": "term|kill"},
				},
				"required": []string{"task_id"},
			}),
		spec("check_background_task", "Status of one task or list all for the session.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"task_id":    map[string]interface{}{"type": "string"},
					"tail_lines": map[string]interface{}{"type": "integer"},
				},
			}),
		spec("schedule_continuation", "Schedule delayed auto-resume: re-inject prompt after delay and/or when a BG task finishes.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"prompt":        map[string]interface{}{"type": "string"},
					"delay_sec":     map[string]interface{}{"type": "integer"},
					"wait_for_task": map[string]interface{}{"type": "string"},
					"label":         map[string]interface{}{"type": "string"},
				},
				"required": []string{"prompt"},
			}),
		spec("watch", "Run a command that finishes LATER and get woken when it does. Use for anything "+
			"whose outcome you will need after this turn: CI builds, deploys, long test suites, migrations, "+
			"backups, remote copies. Creates a durable obligation the harness holds on your behalf; do not "+
			"report the work as done before it fires. The verdict is the command's exit code: use invocations "+
			"that set it (gh run watch --exit-status, kubectl rollout status). Do NOT use shell_execute + hope "+
			"for this. action=create|status|list|cancel.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"action":       map[string]interface{}{"type": "string", "description": "create|status|list|cancel"},
					"command":      map[string]interface{}{"type": "string", "description": "create: shell command, run via bgtask (policy-checked)"},
					"label":        map[string]interface{}{"type": "string", "description": "create: short human label, e.g. 'CI v0.4.29'"},
					"cwd":          map[string]interface{}{"type": "string", "description": "create: workspace-relative working directory"},
					"prompt":       map[string]interface{}{"type": "string", "description": "create: optional extra instructions, appended after the generated verdict"},
					"deadline_sec": map[string]interface{}{"type": "integer", "description": "create: default 3600, max 86400; on expiry the command is killed and you are woken"},
					"id":           map[string]interface{}{"type": "string", "description": "status/cancel: watch id"},
					"reason":       map[string]interface{}{"type": "string", "description": "cancel: required"},
				},
				"required": []string{"action"},
			}),
		spec("cron_list", "List durable cron jobs (recurring schedules). Optional filters: enabled_only, session_id.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"enabled_only": map[string]interface{}{"type": "boolean"},
					"session_id":   map[string]interface{}{"type": "string"},
				},
			}),
		spec("cron_get", "Get one cron job by id, including recent runs.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string"},
				},
				"required": []string{"id"},
			}),
		spec("cron_create", "Create a durable cron job. schedule_kind=cron (5-field cron_expr) or interval (interval_sec>=60). session_id optional (created on first fire if missing). Optional model_id pins catalog model for fires.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name":          map[string]interface{}{"type": "string"},
					"enabled":       map[string]interface{}{"type": "boolean"},
					"schedule_kind": map[string]interface{}{"type": "string", "description": "cron|interval"},
					"cron_expr":     map[string]interface{}{"type": "string", "description": "5-field: min hour dom mon dow"},
					"interval_sec":  map[string]interface{}{"type": "integer"},
					"timezone":      map[string]interface{}{"type": "string", "description": "IANA or Local"},
					"session_id":    map[string]interface{}{"type": "string"},
					"prompt":        map[string]interface{}{"type": "string"},
					"max_runs":      map[string]interface{}{"type": "integer"},
					"model_id":      map[string]interface{}{"type": "string", "description": "catalog slug pin for fires (optional)"},
				},
				"required": []string{"name", "prompt", "schedule_kind"},
			}),
		spec("cron_update", "Update fields on an existing cron job by id.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":            map[string]interface{}{"type": "string"},
					"name":          map[string]interface{}{"type": "string"},
					"enabled":       map[string]interface{}{"type": "boolean"},
					"schedule_kind": map[string]interface{}{"type": "string"},
					"cron_expr":     map[string]interface{}{"type": "string"},
					"interval_sec":  map[string]interface{}{"type": "integer"},
					"timezone":      map[string]interface{}{"type": "string"},
					"session_id":    map[string]interface{}{"type": "string"},
					"prompt":        map[string]interface{}{"type": "string"},
					"max_runs":      map[string]interface{}{"type": "integer"},
					"model_id":      map[string]interface{}{"type": "string"},
				},
				"required": []string{"id"},
			}),
		spec("model_list", "List models: process CLI default plus catalog entries (enabled only in list; no secrets). After listing, use model_add to create missing entries or model_get for full detail. Failover order is model_fallback_chain, not this list.",
			map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			}),
		spec("model_get", "Get one catalog model (or process) by id — includes base_url, api_key_env name, caps, limits, api_key_configured (never the secret).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string", "description": "catalog slug or process"},
				},
				"required": []string{"id"},
			}),
		spec("model_add", "Create a Settings → Models catalog entry. Prefer web research (mcp_tavily / web_fetch) for OpenAI-compatible base_url, context_limit, max_output, and capabilities. NEVER put API secrets in arguments — only api_key_env var NAMES (e.g. GEMINI_API_KEY). Operator puts KEY=secret in $MEMORY/env (Settings → Secrets). Gemini OpenAI path: https://generativelanguage.googleapis.com/v1beta/openai (not /interactions). Empty base_url inherits process --base-url. Empty api_key_env inherits process key; none = no Authorization.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":                 map[string]interface{}{"type": "string", "description": "slug [a-z0-9][a-z0-9._-]{0,63}, e.g. gemini-3.6"},
					"display_name":       map[string]interface{}{"type": "string", "description": "UI label (defaults to id)"},
					"model":              map[string]interface{}{"type": "string", "description": "Provider model string sent on the wire"},
					"kind":               map[string]interface{}{"type": "string", "description": "chat (default) or image. kind=image is gpt-image-* via generate_image, not a session model"},
					"base_url":           map[string]interface{}{"type": "string", "description": "OpenAI-compatible API root; empty = inherit process"},
					"api_key_env":        map[string]interface{}{"type": "string", "description": "Env var NAME(s), comma-separated; never the secret. Empty=inherit; none=no auth"},
					"context_limit":      map[string]interface{}{"type": "integer", "description": "Context window tokens (default 131072 if omitted)"},
					"max_output":         map[string]interface{}{"type": "integer", "description": "Max generation tokens (default 8192 if omitted)"},
					"context_reserve":    map[string]interface{}{"type": "integer", "description": "0 = inherit process reserve"},
					"cap_tools":          map[string]interface{}{"type": "boolean", "description": "default true"},
					"cap_reasoning":      map[string]interface{}{"type": "boolean"},
					"cap_images":         map[string]interface{}{"type": "boolean", "description": "vision / multimodal"},
					"max_images":         map[string]interface{}{"type": "integer", "description": "max image parts per request the provider accepts (0 = unlimited/unknown)"},
					"cap_voice":          map[string]interface{}{"type": "boolean"},
					"enabled":            map[string]interface{}{"type": "boolean", "description": "default true"},
					"sort_order":         map[string]interface{}{"type": "integer"},
					"notes":              map[string]interface{}{"type": "string"},
					"cost_input_per_1m":  map[string]interface{}{"type": "number"},
					"cost_output_per_1m": map[string]interface{}{"type": "number"},
					"cost_notes":         map[string]interface{}{"type": "string"},
				},
				"required": []string{"id", "model"},
			}),
		spec("model_update", "Update an existing catalog model by id (not process). Same fields as model_add; omitted numeric zeros may keep prior values when the server merges. Never put secrets in api_key_env.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":                 map[string]interface{}{"type": "string"},
					"display_name":       map[string]interface{}{"type": "string"},
					"model":              map[string]interface{}{"type": "string"},
					"kind":               map[string]interface{}{"type": "string", "description": "chat|image; omit to keep the existing kind"},
					"base_url":           map[string]interface{}{"type": "string"},
					"api_key_env":        map[string]interface{}{"type": "string"},
					"context_limit":      map[string]interface{}{"type": "integer"},
					"max_output":         map[string]interface{}{"type": "integer"},
					"context_reserve":    map[string]interface{}{"type": "integer"},
					"cap_tools":          map[string]interface{}{"type": "boolean"},
					"cap_reasoning":      map[string]interface{}{"type": "boolean"},
					"cap_images":         map[string]interface{}{"type": "boolean"},
					"max_images":         map[string]interface{}{"type": "integer", "description": "0 = unlimited; omit to keep"},
					"cap_voice":          map[string]interface{}{"type": "boolean"},
					"enabled":            map[string]interface{}{"type": "boolean"},
					"sort_order":         map[string]interface{}{"type": "integer"},
					"notes":              map[string]interface{}{"type": "string"},
					"cost_input_per_1m":  map[string]interface{}{"type": "number"},
					"cost_output_per_1m": map[string]interface{}{"type": "number"},
					"cost_notes":         map[string]interface{}{"type": "string"},
				},
				"required": []string{"id"},
			}),
		spec("agent_preset_list", "List subprocess presets (ADR-0030): driver, command, detected badge. Create/edit in Settings → Agents. Then session_set_agent_preset to lock this session.",
			map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}),
		spec("agent_preset_get", "Get one subprocess preset by id (no secrets).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string"},
				},
				"required": []string{"id"},
			}),
		spec("session_set_subprocess_context", "Set what context this session injects into subprocess agents (call_agent_process and routed turns). context is a list: compact, full, memory, read_paths; or none/auto. Default is full+memory. Pass context=[] or clear=true to inherit the preset/global default. Echoes the effective config.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"context":   map[string]interface{}{"description": "source list, or none/auto/clear"},
					"max_chars": map[string]interface{}{"type": "integer", "description": "total cap (default 16000)"},
					"clear":     map[string]interface{}{"type": "boolean", "description": "revert to default"},
				},
			}),
		spec("session_set_agent_preset", "Lock this session to a subprocess preset (every user turn routes there; no Marble model call). Empty string clears the lock. Mutually exclusive with session_set_model. Applies next turn if busy.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"preset_id": map[string]interface{}{"type": "string", "description": "enabled preset id from agent_preset_list, or empty to clear"},
				},
			}),
		spec("model_fallback_chain", "Get or set the ordered model fallback chain used when a chat call fails with a hard provider error (timeout, 5xx, 404 model-gone, connection, auth/rate-limit). Failover does not fire on user-content errors and does not pick the cheapest model. action=get|set. scope=global (Settings) or session (this session override). chain is catalog ids and/or process, tried in order after the active model. inherit=true on session scope clears the override. A fallback model may have lower quality or tighter limits; once chosen it is kept for the rest of the turn.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"action":  map[string]interface{}{"type": "string", "description": "get (default) | set"},
					"scope":   map[string]interface{}{"type": "string", "description": "global (default) | session"},
					"chain":   map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "ordered catalog ids / process"},
					"inherit": map[string]interface{}{"type": "boolean", "description": "session scope: clear override and use the global chain"},
				},
			}),
		spec("session_set_model", "Set this session's catalog model_id for the *next* turn (empty string = process default). Clears subprocess session lock. Safe during the current turn. model_id must exist and be enabled (model_list / model_add first). Does not change the fallback chain — use model_fallback_chain for per-session failover order.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"model_id": map[string]interface{}{"type": "string", "description": "enabled catalog slug from model_list, or empty for process default"},
				},
			}),
		// Desktop peer (ADR-0020)
		spec("computer_list", "List Marble Peer (aka Pier / desktop computer) agents and online status.",
			map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}),
		spec("computer_bind", "Bind this session to a computer_id for subsequent computer_* tools (empty clears). Marble Peer = remote desktop hands. Returns the peer's os and caps (browser/desktop/confirm/exec) — check caps.exec before relying on computer_exec.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id": map[string]interface{}{"type": "string"},
				},
			}),
		spec("computer_screenshot", "Capture peer primary display (JPEG, max edge 1280) as an image attachment, or a REGION of it at native detail. meta.w/h are IMAGE pixels (click space); meta.screen_w/h are full display; meta.scale = display px per image px; meta.region = captured display area; meta.downscaled = fewer image px than display px (small targets unreliable). SMALL TARGETS (phone/VM mirror, dense table, tiny controls): pass region={x,y,w,h} in the pixels of the image you are looking at to get that area at full detail; clicks then use the new image's pixels (mapped back by the peer) and post-click shots stay zoomed until you take a screenshot without region. meta.window_title/meta.focused_app are best-effort (may be absent). After a desktop click, type, or key, a post-action shot is already attached — do NOT immediately re-call this. USE when CDP fails, click_text/click_button miss, or for non-browser apps. Look at pixels; if ui_unchanged after clicks/type → computer_confirm. To READ peer state (files, logs, config, installed software) prefer computer_exec over screenshotting a terminal — a >40-line-tall window truncates output you cannot scroll. Native dialogs/popovers invisible in the JPEG (payment sheets, menus): computer_ax when the peer advertises caps.a11y.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id": map[string]interface{}{"type": "string"},
					"region": map[string]interface{}{
						"type":        "object",
						"description": "Optional crop {x,y,w,h}. Default space=image: pixels of the latest screenshot (same space as clicks). Omit for full screen.",
						"properties": map[string]interface{}{
							"x": map[string]interface{}{"type": "integer"}, "y": map[string]interface{}{"type": "integer"},
							"w": map[string]interface{}{"type": "integer"}, "h": map[string]interface{}{"type": "integer"},
						},
					},
					"space":    map[string]interface{}{"type": "string", "description": "image (default) | screen: coordinates of region"},
					"scale":    map[string]interface{}{"type": "number", "description": "Optional image px per display px (1.0 = display resolution). Default: all captured detail (2× on Retina), within max_edge."},
					"max_edge": map[string]interface{}{"type": "integer", "description": "Optional longest-edge cap (default 1280; 0 = uncapped up to 4096)."},
				},
			}),
		spec("computer_desktop_act", "OS-level click/type/key on Marble Peer. Click coords are IMAGE pixels from the latest screenshot (meta.w×meta.h), not necessarily full screen size. Workflow: screenshot → LOOK → click button=1. click, type, AND key return a post-action screenshot in the same result when the peer sends one (attachment_id top-level); an older peer that omits the key screenshot still returns the key result. If ui_unchanged=true STOP repeating — the click missed or the text did not land in a focused field. If focus_changed=true the keystrokes went to a different app and the text did NOT land in the intended window — read typed_into and expected_app, then click the target or pass expect_app before typing again. expect_app is the app that must be frontmost to receive this input; the peer activates it and refuses if it cannot. Near-duplicate clicks and repeated identical typed text both escalate. Prefer click_button for labeled web buttons. To run a command and read its actual output (not a screenshot of a terminal), use computer_exec instead of type into a shell window. Native dialogs/popovers (payment sheets, menus): computer_ax click by element_token when caps.a11y.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id": map[string]interface{}{"type": "string"},
					"action":      map[string]interface{}{"type": "string", "description": "click|type|key"},
					"x":           map[string]interface{}{"type": "integer", "description": "X in latest screenshot IMAGE space (meta.w)"},
					"y":           map[string]interface{}{"type": "integer", "description": "Y in latest screenshot IMAGE space (meta.h)"},
					"text":        map[string]interface{}{"type": "string"},
					"key":         map[string]interface{}{"type": "string"},
					"button":      map[string]interface{}{"type": "string", "description": "1=left (default), 2=middle, 3=right. Never empty."},
					"zoom":        map[string]interface{}{"type": "boolean", "description": "click only: post-click shot is a native-detail crop centred on the click (verify you hit the intended control). Later clicks use that crop's pixels."},
					"expect_app":  map[string]interface{}{"type": "string", "description": "the app that must be frontmost to receive this input; the peer activates it and refuses if it cannot."},
				},
				"required": []string{"action"},
			}),
		spec("computer_ax", "Read and click the peer's native accessibility tree (AT-SPI/UIA/AX). Sees native dialogs and popovers that screenshots and CDP miss — payment sheets, menus, OS prompts. Workflow: action=list → pick pid+window_id → action=state (optional query, optional screenshot=true) → action=click with element_token from that state. Tokens are per-session and expire on the next state read; re-state before clicking again. Coordinate clicks need x,y plus capture_id from the same state. Requires caps.a11y. Fall back to computer_screenshot + computer_desktop_act when the tree is empty or the peer lacks the cap.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id":   map[string]interface{}{"type": "string"},
					"action":        map[string]interface{}{"type": "string", "description": "list|state|click"},
					"pid":           map[string]interface{}{"type": "integer", "description": "Process id from action=list (required for state and click)"},
					"window_id":     map[string]interface{}{"type": "integer", "description": "Window id from action=list (required for state and click)"},
					"query":         map[string]interface{}{"type": "string", "description": "state only: optional filter over the tree"},
					"screenshot":    map[string]interface{}{"type": "boolean", "description": "state only: also capture the window as a PNG attachment"},
					"session":       map[string]interface{}{"type": "string", "description": "click only: session label from the matching state read, if the peer returned one"},
					"element_token": map[string]interface{}{"type": "string", "description": "click: token from the latest state tree. Expires on the next state read."},
					"x":             map[string]interface{}{"type": "integer", "description": "click: window-space x when not using element_token"},
					"y":             map[string]interface{}{"type": "integer", "description": "click: window-space y when not using element_token"},
					"capture_id":    map[string]interface{}{"type": "string", "description": "click: capture_id from the state that produced the x,y coordinates"},
				},
				"required": []string{"action"},
			}),
		spec("computer_exec", "Run a shell command ON THE BOUND PEER (powershell.exe on Windows, bash/sh on macOS/Linux) and return stdout/stderr/exit_code as text. PREFER THIS over computer_desktop_act type into a terminal window for reading peer state (config files, logs, installed software, env) or running install/verification commands — a screenshot of a terminal truncates at the visible window height and cannot be scrolled; this cannot. Output is capped (~64KB per stream; truncated=true if cut). Requires the peer to advertise caps.exec (check computer_bind/computer_list).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id": map[string]interface{}{"type": "string"},
					"command":     map[string]interface{}{"type": "string"},
					"cwd":         map[string]interface{}{"type": "string", "description": "Working directory on the peer (optional)"},
					"timeout_sec": map[string]interface{}{"type": "integer", "description": "Default 60s, max 300s"},
				},
				"required": []string{"command"},
			}),
		spec("computer_browser_ensure", "On the peer: sync operator Chrome logins into a CDP-capable mirror profile and start/attach that browser. Chrome blocks debugging on the daily profile path — mirror keeps cookies/logins. Call first before other browser tools. force=true re-syncs and restarts the mirror window (does not kill daily Chrome).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id": map[string]interface{}{"type": "string"},
					"force":       map[string]interface{}{"type": "boolean", "description": "Re-sync logins from daily Chrome and restart the automation mirror browser"},
				},
			}),
		spec("computer_browser_tabs", "List browser tabs on peer (CDP). Uses operator Chrome when browser_mode=user.",
			map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"computer_id": map[string]interface{}{"type": "string"}},
			}),
		spec("computer_browser_open", "Open URL in peer browser (operator's logged-in Chrome when configured).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id": map[string]interface{}{"type": "string"},
					"url":         map[string]interface{}{"type": "string"},
					"new_tab":     map[string]interface{}{"type": "boolean"},
				},
				"required": []string{"url"},
			}),
		spec("computer_browser_snapshot", "Page text snapshot of active tab (CDP). For Gmail: list_rows / message.body. If result has snapshot error, cdp timeout, bot_wall/akam-sw, or empty text: immediately call computer_screenshot and steer from the image (desktop click or report UI).",
			map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"computer_id": map[string]interface{}{"type": "string"}},
			}),
		spec("computer_browser_act", "Browser CDP on Marble Peer. Prefer for web UIs. actions: open_gmail|search_gmail|click_button|click_text|open|click|type|press|eval|wait|set_input_files. Prefer click_button for labeled buttons (Create…, Save…); click_text for links/rows. Do NOT use jQuery :contains selectors. wait: text=substring and/or target=CSS, x=timeout_ms. set_input_files: absolute peer paths. On cdp timeout / not_found / ambiguous / bot wall — STOP CDP retries; screenshot then desktop click or computer_confirm.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id": map[string]interface{}{"type": "string"},
					"action":      map[string]interface{}{"type": "string", "description": "open_gmail|search_gmail|click_button|click_text|open|click|type|press|eval|wait|set_input_files"},
					"target":      map[string]interface{}{"type": "string", "description": "CSS selector (no :contains); URL for open; optional file input selector for set_input_files"},
					"text":        map[string]interface{}{"type": "string", "description": "button label / query / typed text; for wait: substring; for set_input_files: absolute peer path(s)"},
					"x":           map[string]interface{}{"type": "integer", "description": "click x; for wait: timeout_ms (default 10000, max 60000)"},
					"y":           map[string]interface{}{"type": "integer"},
				},
				"required": []string{"action"},
			}),
		// Local browser (ADR-0044 P0) — harness-host Chrome, distinct from peer computer_browser_*
		spec("browser_ensure", "Start or attach the local Chrome/Chromium for this session's profile "+
			"(persistent --user-data-dir; cookies/logins survive). Call before other browser_* tools. "+
			"force=true restarts only the Marble-managed debug Chrome, never the operator's daily browser. "+
			"Google sign-in is a human step: if the profile is logged out, stop and ask the operator to sign in in the headful window.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"force":   map[string]interface{}{"type": "boolean"},
					"profile": map[string]interface{}{"type": "string", "description": "configured profile name; empty = session override or default_profile"},
				},
			}),
		spec("browser_tabs", "List local browser tabs (id, title, url) via CDP, including window.open popups. "+
			"Optional activate=<tab_id> brings that tab to the front (Target.activateTarget) and makes it the session active tab for snapshot/act.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"activate": map[string]interface{}{"type": "string", "description": "CDP tab/target id to activate; empty = list only"},
				},
			}),
		spec("browser_open", "Open a URL in the local Chrome profile. Honours allowed_origins. "+
			"new_tab=true returns the new tab id. Optional tab=<id> navigates that tab without changing the session active tab.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"url":     map[string]interface{}{"type": "string"},
					"new_tab": map[string]interface{}{"type": "boolean"},
					"tab":     map[string]interface{}{"type": "string", "description": "CDP tab/target id; empty = session active tab"},
				},
				"required": []string{"url"},
			}),
		spec("browser_snapshot", "Page text snapshot of the active local tab (CDP). Optional tab=<id> snapshots that tab without changing the session active tab. "+
			"window.open popups become the active tab automatically. If result has snapshot error, cdp timeout, bot_wall/akam-sw, auth_wall, or empty text: stop CDP retries; snapshot again, browser_handoff on a Google/human wall, or report. Do not use computer_screenshot for the local browser. Optional attach_screenshot=true captures a viewport PNG and stages it as a durable chat attachment (attachment_id).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"attach_screenshot": map[string]interface{}{"type": "boolean", "description": "If true, capture a viewport PNG after the text snapshot and stage it as a chat attachment. Default false."},
					"tab":               map[string]interface{}{"type": "string", "description": "CDP tab/target id; empty = session active tab"},
				},
			}),
		spec("browser_profile", "List, inspect, or select a configured local browser profile. "+
			"action=list|status|select. The agent cannot invent paths — names must already be in browser.json. "+
			"status returns exists, cdp_capable, signed-in emails from Preferences, and signed-in origins (host only), never cookie values.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"action":  map[string]interface{}{"type": "string", "description": "list|status|select"},
					"profile": map[string]interface{}{"type": "string", "description": "configured profile name (required for select)"},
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
		spec("browser_act", "Local Chrome CDP. actions: click_button|click_text|open|click|type|press|eval|wait|set_input_files. "+
			"Prefer click_button for labeled buttons; click_text for links/rows. wait: text=substring and/or target=CSS, x=timeout_ms. "+
			"set_input_files: absolute workspace paths. type mode=insert|native (default insert); native sends per-rune key events so Chrome password-save heuristics fire. "+
			"Optional tab=<id> acts on that tab without changing the session active tab. "+
			"On cdp timeout / not_found / ambiguous / bot_wall / auth_wall — STOP CDP retries; "+
			"browser_snapshot, then browser_handoff if a human/Google/OTP step is needed. Never type a Google password. open_gmail/search_gmail stay peer-only.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"action": map[string]interface{}{"type": "string", "description": "click_button|click_text|open|click|type|press|eval|wait|set_input_files"},
					"target": map[string]interface{}{"type": "string"},
					"text":   map[string]interface{}{"type": "string"},
					"mode":   map[string]interface{}{"type": "string", "description": "type only: insert|native (default insert)"},
					"x":      map[string]interface{}{"type": "integer"},
					"y":      map[string]interface{}{"type": "integer"},
					"tab":    map[string]interface{}{"type": "string", "description": "CDP tab/target id; empty = session active tab"},
				},
				"required": []string{"action"},
			}),
		spec("browser_credentials", "Managed-profile password vault. action=list|lookup|fill|store. "+
			"list/lookup never return the secret. fill decrypts in-process and types with native key events (target selector or focused field). "+
			"store writes origin+username+password and requires operator Accept (risk credential_write). "+
			"Refuses system/attach profiles and public-suffix origins. Never echo password.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"action":   map[string]interface{}{"type": "string", "description": "list|lookup|fill|store"},
					"origin":   map[string]interface{}{"type": "string", "description": "https origin or host"},
					"username": map[string]interface{}{"type": "string"},
					"password": map[string]interface{}{"type": "string", "description": "store only; masked in transcript"},
					"target":   map[string]interface{}{"type": "string", "description": "fill: CSS selector; empty = activeElement"},
					"tab":      map[string]interface{}{"type": "string", "description": "CDP tab/target id; empty = session active tab"},
				},
				"required": []string{"action"},
			}),
		spec("payment_profiles", "Saved payment profiles (contact + card metadata). action=list|get|create|update|delete. "+
			"list/get return brand, last4, expiry, contact — never PAN/CVV or vault ciphertext. "+
			"create/update accept pan/cvv and write them to the oscrypt vault; results never echo secrets. "+
			"A profile without a card is valid (contact-only). Prefer Settings → Payments for operator entry.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"action":          map[string]interface{}{"type": "string", "description": "list|get|create|update|delete"},
					"id":              map[string]interface{}{"type": "string", "description": "profile slug"},
					"label":           map[string]interface{}{"type": "string"},
					"holder_name":     map[string]interface{}{"type": "string"},
					"email":           map[string]interface{}{"type": "string"},
					"phone":           map[string]interface{}{"type": "string"},
					"billing_address": map[string]interface{}{"type": "object"},
					"card_expiry":     map[string]interface{}{"type": "string", "description": "MM/YY or MM/YYYY"},
					"pan":             map[string]interface{}{"type": "string", "description": "create/update only; vaulted; masked in transcript"},
					"cvv":             map[string]interface{}{"type": "string", "description": "create/update only; vaulted; masked in transcript"},
				},
				"required": []string{"action"},
			}),
		spec("payment_fill", "Fill a saved payment profile into the local browser checkout. "+
			"Walks frames, auto-detects card fields (autocomplete then name/id), and types with native key events. "+
			"PAN/CVV are typed only into processor-allowlisted frame origins; a card field on any other origin aborts with no keystrokes. "+
			"Contact fields are refused in a cross-site overlay iframe. "+
			"Before typing PAN or CVV, operator Accept is required (risk=money). Contact-only fills skip confirm. "+
			"Result lists profile, brand+last4, and {field_kind, frame_origin, filled} — never secret values.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"profile": map[string]interface{}{"type": "string", "description": "payment profile slug"},
					"target":  map[string]interface{}{"type": "string", "description": "optional CSS selector"},
					"fields":  map[string]interface{}{"type": "object", "description": "optional map, e.g. {\"card_number\":\"auto\",\"cvv\":\"auto\"}; omit to auto-detect"},
					"tab":     map[string]interface{}{"type": "string", "description": "CDP tab/target id; empty = session active tab"},
				},
				"required": []string{"profile"},
			}),
		spec("computer_confirm", "Ask a human to Accept/Deny a high-risk action (default DENY after 120s). Surfaces in Marble harness UI (Accept/Deny card in the session), AND on the peer (notification/tray/mini-UI). Prefer telling the user to click Accept in Marble if they are remote from the peer. Do not assume acceptance.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"computer_id": map[string]interface{}{"type": "string"},
					"prompt":      map[string]interface{}{"type": "string", "description": "Clear description of what you want permission to do"},
					"risk":        map[string]interface{}{"type": "string", "description": "e.g. high, money, auth"},
				},
				"required": []string{"prompt"},
			}),
		spec("computer_stop", "Cancel in-flight peer action.",
			map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"computer_id": map[string]interface{}{"type": "string"}},
			}),
		spec("cron_delete", "Delete a cron job by id.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string"},
				},
				"required": []string{"id"},
			}),
		spec("cron_run", "Fire a cron job immediately (run now). Does not shift the regular schedule.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string"},
				},
				"required": []string{"id"},
			}),
		spec("manage_sinks", "Create and manage turn sinks (ADR-0028): mirror finished turns to Orb, Slack, ntfy, Discord, webhook, or stdout. action=list|get|create|update|delete|test|set_override|pause_all|resume_all|set_base|env_names. NEVER put secrets in arguments — only secret_env env-var NAMES (e.g. ORB_AK). Operator stores KEY=secret in $MEMORY/env (Settings → Secrets). create requires id+type; orb needs topic_id; slack/discord need secret_env (webhook URL env name); ntfy needs topic; webhook needs url+template (defaults supplied). set_override is THIS session only (override=inherit|on|off).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"action":         map[string]interface{}{"type": "string", "description": "list|get|create|update|delete|test|set_override|pause_all|resume_all|set_base|env_names"},
					"id":             map[string]interface{}{"type": "string", "description": "sink id slug, e.g. orb"},
					"type":           map[string]interface{}{"type": "string", "description": "orb|webhook|slack|discord|ntfy|stdout"},
					"enabled":        map[string]interface{}{"type": "boolean", "description": "global default; per-session override can still force on/off"},
					"deep_link_base": map[string]interface{}{"type": "string", "description": "per-sink origin override (https://host:8080)"},
					"secret_env":     map[string]interface{}{"type": "string", "description": "env var NAME only, never the secret"},
					"topic_id":       map[string]interface{}{"type": "string", "description": "orb topic t_…"},
					"api_base":       map[string]interface{}{"type": "string", "description": "orb API origin; default https://api.dev.orbnet.app"},
					"title_prefix":   map[string]interface{}{"type": "string", "description": "orb banner prefix, default 'marble: '"},
					"url":            map[string]interface{}{"type": "string", "description": "webhook URL"},
					"method":         map[string]interface{}{"type": "string", "description": "POST|PUT|PATCH"},
					"headers":        map[string]interface{}{"type": "object", "additionalProperties": map[string]interface{}{"type": "string"}},
					"template":       map[string]interface{}{"type": "string", "description": "webhook Go text/template body over TurnEvent"},
					"channel":        map[string]interface{}{"type": "string"},
					"username":       map[string]interface{}{"type": "string"},
					"icon_emoji":     map[string]interface{}{"type": "string"},
					"avatar_url":     map[string]interface{}{"type": "string"},
					"server":         map[string]interface{}{"type": "string", "description": "ntfy server, default https://ntfy.sh"},
					"topic":          map[string]interface{}{"type": "string", "description": "ntfy topic"},
					"priority":       map[string]interface{}{"type": "integer", "description": "ntfy 1–5"},
					"format":         map[string]interface{}{"type": "string", "description": "stdout plain|json"},
					"filters": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"kinds":            map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "complete|error|stop|cron|continuation"},
							"skip_empty":       map[string]interface{}{"type": "boolean"},
							"skip_cron":        map[string]interface{}{"type": "boolean"},
							"only_sessions":    map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
							"skip_sessions":    map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
							"min_chars":        map[string]interface{}{"type": "integer"},
							"min_interval_sec": map[string]interface{}{"type": "integer"},
						},
					},
					"override":              map[string]interface{}{"type": "string", "description": "set_override: inherit|on|off"},
					"global_deep_link_base": map[string]interface{}{"type": "string", "description": "set_base: default origin for /s/{id} links"},
				},
				"required": []string{"action"},
			}),
		spec("get_context_usage", "Current context usage estimate and token totals.",
			map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}),
		spec("session_compact", "Compact context by LLM-summarizing older history (system agent). Use when context is high.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"style":       map[string]interface{}{"type": "string"},
					"keep_last_n": map[string]interface{}{"type": "integer"},
				},
			}),
		spec("memory_search", "Search agent memory (session/daily/knowledge) by keywords and tags. There is no time filter; do not pass since or until.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query":       map[string]interface{}{"type": "string"},
					"tags":        map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"scope":       map[string]interface{}{"type": "string"},
					"max_results": map[string]interface{}{"type": "integer"},
				},
				"required": []string{"query"},
			}),
		spec("memory_fetch", "Fetch a memory file by path, topic, or session_id. Optional heading returns only the section whose heading contains that text.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":       map[string]interface{}{"type": "string"},
					"topic":      map[string]interface{}{"type": "string"},
					"session_id": map[string]interface{}{"type": "string"},
					"heading":    map[string]interface{}{"type": "string", "description": "Case-insensitive ATX heading substring. Returns that section, or the whole file with a note if nothing matches."},
				},
			}),
		spec("memory_write", "Persist intentional knowledge under $MEMORY/knowledge/.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"topic":   map[string]interface{}{"type": "string"},
					"content": map[string]interface{}{"type": "string"},
					"tags":    map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"mode":    map[string]interface{}{"type": "string", "description": "append|overwrite"},
				},
				"required": []string{"topic", "content"},
			}),
		spec("skill_search", "Search available skills by keyword; metadata only.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query":       map[string]interface{}{"type": "string"},
					"max_results": map[string]interface{}{"type": "integer"},
				},
			}),
		spec("skill_load", "Load full SKILL.md or a reference file for a named skill.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name": map[string]interface{}{"type": "string"},
					"ref":  map[string]interface{}{"type": "string"},
				},
				"required": []string{"name"},
			}),
		spec("generate_image", "Raster image generation via an OpenAI-compatible Images API (gpt-image-2.5-sunburst/flare); writes into the workspace, attaches to chat, optional vectorize for true SVG. Use a kind=image catalog row — these models are not session chat models.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"prompt":        map[string]interface{}{"type": "string", "description": "What to draw"},
					"path":          map[string]interface{}{"type": "string", "description": "Workspace-relative output file; default generated/image-<unix-ts>.png"},
					"model_id":      map[string]interface{}{"type": "string", "description": "Catalog id of a kind=image row; default is the first enabled image model"},
					"size":          map[string]interface{}{"type": "string", "description": "Default 1024x1024 (also 1024x1536, 1536x1024, auto)"},
					"quality":       map[string]interface{}{"type": "string", "description": "low|medium|high|xhigh|max|auto; default medium"},
					"background":    map[string]interface{}{"type": "string", "description": "Default transparent"},
					"output_format": map[string]interface{}{"type": "string", "description": "Default png"},
					"n":             map[string]interface{}{"type": "integer", "description": "Default 1, max 4. Extra files are suffixed -2, -3, …"},
					"vectorize":     map[string]interface{}{"type": "boolean", "description": "Also write a sibling .svg via vtracer. Default false. gpt-image models emit raster only."},
					"attach":        map[string]interface{}{"type": "boolean", "description": "Stage a durable chat attachment. Default true."},
				},
				"required": []string{"prompt"},
			}),
		spec("attach_from_url", "HTTP(S) GET image URL(s) and stage durable chat attachments (png/jpeg/webp/gif). After search returns image URLs, call this then cite attachment_id. Do not shell-curl images unless this tool fails. Pass url (single) or urls (max 4). SVG rejected. LAN allowed; cloud metadata blocked. 8 MiB max. Provenance stored; not a license clearance. Optional name/alt/credit/license/source_page.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"url":         map[string]interface{}{"type": "string", "description": "Single image URL (http/https)"},
					"urls":        map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Batch, max 4; do not also pass url"},
					"name":        map[string]interface{}{"type": "string", "description": "Display name for a single URL"},
					"alt":         map[string]interface{}{"type": "string"},
					"source_page": map[string]interface{}{"type": "string", "description": "Page where the image was found"},
					"credit":      map[string]interface{}{"type": "string"},
					"license":     map[string]interface{}{"type": "string", "description": "Claimed license text; not validated"},
				},
			}),
		spec("view_image", "Read a workspace image and show its pixels to the model on the next call. Use this when an image is already on disk (user overflow spill, generate_image output, a downloaded file) and you need to see it. path is workspace-relative or absolute under the workspace. png/jpeg/webp/gif only; SVG is rejected. Optional detail is low|high|auto (default auto). Returns attachment_id; the harness injects the image. Prefer this over message_attach when you need to look at the image yourself.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":   map[string]interface{}{"type": "string", "description": "Workspace-relative or absolute path under the workspace"},
					"detail": map[string]interface{}{"type": "string", "description": "low|high|auto; default auto"},
				},
				"required": []string{"path"},
			}),
		spec("message_attach", "Attach an image or basic document to the chat transcript (durable chip the operator can download). Prefer this over attach_file when the user wants files in the chat. Images: png/jpeg/webp/gif. Docs: txt/md/csv/json/html/svg (SVG is a document, not an inline image). No audio/PDF. Prefer workspace path. For remote image URLs use attach_from_url instead of downloading then attaching. Not re-injected as a full tool result.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path": map[string]interface{}{"type": "string", "description": "Workspace-relative path"},
					"name": map[string]interface{}{"type": "string", "description": "Display name"},
				},
				"required": []string{"path"},
			}),
		spec("attach_file", "Attach a workspace file to the current reply for UI inline/download (not re-injected into model context).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":   map[string]interface{}{"type": "string"},
					"as":     map[string]interface{}{"type": "string"},
					"inline": map[string]interface{}{"type": "boolean"},
				},
				"required": []string{"path"},
			}),
		// web_fetch (ADR-0012) — direct URL retrieval after search returns real URLs
		spec("web_fetch", "HTTP(S) GET a URL for deeper analysis. HTML/text is returned as markdown; JSON is returned raw. Prefer after web search (e.g. mcp_tavily_tavily_search) returns real URLs — do not invent URLs. For image URLs use attach_from_url instead. Use Tavily extract/crawl only when fetch fails or multi-page crawl is needed. Prefer over shell curl. LAN/private hosts allowed; cloud metadata blocked.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"url": map[string]interface{}{
						"type":        "string",
						"description": "Absolute http or https URL from search results or user",
					},
					"max_bytes": map[string]interface{}{
						"type":        "integer",
						"description": "Optional download size cap (default 2MiB)",
					},
				},
				"required": []string{"url"},
			}),
		// call_agent_process (ADR-0014) — external coding harnesses
		spec("call_agent_process", "Run an external coding agent headless (format=grok|claude|opencode|codex). background=true waits in-process by default and returns the completed result (status, exit_code, result) when the agent exits — do not poll and do not schedule_continuation for that call. Pass wait=false only to detach: that returns immediately with agent_task_id and the harness posts a completion callback automatically — do not poll in a loop and do not call schedule_continuation for it. Poll {\"task_id\"}, progress.alive / alive_age_sec / phase / signals, and stuck_hint apply only to detached (wait:false) tasks. Judge detached progress by those signals (session state, process I/O+CPU, child processes, output, cwd) — not identical poll text or missing file writes; agents often reason for many minutes before editing. stuck_hint means every measured signal has been quiet for stuck_after_sec; read stuck_reason before killing. Short implement prompts beat long CRITICAL essays. Defaults (agent_process.json): medium effort, --no-plan, max-turns~40, timeout~15m. context defaults to full+memory (session transcript + memory hits); pass context=[] or none for a throwaway isolated run. env_mode defaults to \"subscription\": API-key and base-URL vars are withheld so the child uses its own logged-in login; pass env_mode=\"inherit\" only when the child must authenticate with an API key. Kill: {\"task_id\",\"kill\":true}. Prefer Marble tools for simple edits.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"format": map[string]interface{}{
						"type":        "string",
						"description": "Driver: grok | claude | opencode | codex",
					},
					"prompt": map[string]interface{}{
						"type":        "string",
						"description": "Focused implement task (edit these files, then stop). Avoid multi-page planning essays.",
					},
					"cwd": map[string]interface{}{
						"type":        "string",
						"description": "Working directory relative to Marble workspace (default root)",
					},
					"workdir": map[string]interface{}{
						"type":        "string",
						"description": "Dedicated subdir under cwd/workspace (created if missing). Prefer real repo root for app fixes, not empty workdirs.",
					},
					"background": map[string]interface{}{
						"type":        "boolean",
						"description": "If true, start a tracked background agent. Default wait=true blocks until it exits and returns the completed result. wait=false returns agent_task_id immediately; the harness posts a completion callback.",
					},
					"wait": map[string]interface{}{
						"type":        "boolean",
						"description": "With background=true: block until the agent exits (default true). wait=false detaches and returns immediately.",
					},
					"wait_timeout_sec": map[string]interface{}{
						"type":        "integer",
						"description": "With background=true and wait: cap how long this tool call blocks. Default is the task timeout (timeout_sec / agent_process.json). On expiry the task keeps running and a callback is posted when it finishes.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Poll a detached (wait:false) background agent task, or use with kill=true. Do not poll in a loop; the harness posts a completion callback.",
					},
					"kill": map[string]interface{}{
						"type":        "boolean",
						"description": "With task_id: terminate the agent process group",
					},
					"detail": map[string]interface{}{
						"type":        "boolean",
						"description": "On poll: include full command/prompt (default omits bulky fields while running)",
					},
					"output_format": map[string]interface{}{
						"type":        "string",
						"description": "plain | json (default json when supported)",
					},
					"timeout_sec": map[string]interface{}{
						"type":        "integer",
						"description": "Wall timeout seconds. Default 900s (default_timeout_sec in agent_process.json). Bounded by max_timeout_sec from that file, which is configurable up to 7200. A value above the configured max is clamped to max_timeout_sec and does not error.",
					},
					"model": map[string]interface{}{
						"type":        "string",
						"description": "Optional model id passed to the child CLI",
					},
					"extra_args": map[string]interface{}{
						"type":        "array",
						"items":       map[string]interface{}{"type": "string"},
						"description": "Allowlisted CLI flags, e.g. [\"--effort\",\"low\",\"--max-turns\",\"25\",\"--no-plan\"]",
					},
					"context": map[string]interface{}{
						"description": "Source list compact|full|memory|read_paths, or none/auto. Default full+memory. [] or none = isolated run.",
					},
					"context_max_chars": map[string]interface{}{
						"type":        "integer",
						"description": "Total injected-context cap (default 16000)",
					},
					"env_mode": map[string]interface{}{
						"type":        "string",
						"enum":        []string{"subscription", "inherit"},
						"description": "Child env policy. subscription (default) withholds API-key and base-URL vars so claude/grok/opencode/codex use their own logged-in login; inherit passes the full harness env (Settings → Secrets) so the child can bill an API key.",
					},
				},
			}),
		// mpub (ADR-0009 + visibility) — human-facing pages under $MEMORY/mpub
		spec("mpub_publish", "Publish content to Marble mpub ($MEMORY/mpub). Default visibility is private (allowlisted admins only when OAuth is on). Set visibility=public only when the user explicitly asks to share openly. HTML preferred; markdown ok. For images, pass workspace file paths in assets and reference each by bare file name (<img src=\"shot.png\"> or ![alt](shot.png)) — do not inline base64. For a large body already on disk, pass content_path instead of content. The result reports bytes, sha256, stored assets and warnings (unresolved relative refs, leftover placeholders) — check warnings before telling the user it is done.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"slug": map[string]interface{}{
						"type":        "string",
						"description": "Required URL segment [a-z0-9-], e.g. foo-research",
					},
					"title":   map[string]interface{}{"type": "string"},
					"content": map[string]interface{}{"type": "string", "description": "Body (HTML preferred; markdown ok). Give this or content_path."},
					"content_path": map[string]interface{}{
						"type":        "string",
						"description": "Workspace file to publish as the body instead of inline content (max 2 MiB). content_type is inferred from .html/.md/.txt when omitted.",
					},
					"assets": map[string]interface{}{
						"type":        "array",
						"items":       map[string]interface{}{"type": "string"},
						"description": "Workspace image paths (png/jpg/gif/webp/avif/svg, <=10 MiB each, names [A-Za-z0-9._-] without spaces) served at /mpub/{slug}/{file name}. Reference by bare file name in the body. Adds/replaces by name; assets from earlier publishes are kept.",
					},
					"content_type": map[string]interface{}{
						"type":        "string",
						"description": "text/html (default) | text/markdown | text/plain",
					},
					"if_exists": map[string]interface{}{
						"type":        "string",
						"description": "overwrite (default) | fail",
					},
					"visibility": map[string]interface{}{
						"type":        "string",
						"description": "private (default for new) | public. Omit on overwrite to keep existing visibility.",
					},
					"tags": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
				},
				"required": []string{"slug"},
			}),
		spec("mpub_list", "List published mpub documents (slug, title, url, visibility).",
			map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}),
		spec("mpub_get", "Fetch an mpub document by slug (meta, content, bytes, sha256, assets).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"slug": map[string]interface{}{"type": "string"},
				},
				"required": []string{"slug"},
			}),
		spec("mpub_unpublish", "Delete a published mpub document by slug.",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"slug": map[string]interface{}{"type": "string"},
				},
				"required": []string{"slug"},
			}),
		spec("mpub_set_visibility", "Set an mpub page to public or private (promote/demote without rewriting body).",
			map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"slug":       map[string]interface{}{"type": "string"},
					"visibility": map[string]interface{}{"type": "string", "description": "public | private"},
				},
				"required": []string{"slug", "visibility"},
			}),
	}
}

func spec(name, desc string, params map[string]interface{}) model.ToolSpec {
	return model.ToolSpec{
		Type: "function",
		Function: model.ToolFunctionSchema{
			Name:        name,
			Description: desc,
			Parameters:  params,
		},
	}
}
