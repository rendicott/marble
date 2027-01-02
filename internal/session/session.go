package session

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rendicott/marble/internal/agentproc"
	"github.com/rendicott/marble/internal/memory"
	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/search"
)

// Event is a streamable update for the UI.
type Event struct {
	Type          string                 `json:"type"`
	SessionID     string                 `json:"session_id"`
	Message       *Message               `json:"message,omitempty"`
	Tool          *ToolInfo              `json:"tool,omitempty"`
	Attachment    *AttachmentInfo        `json:"attachment,omitempty"`
	Turn          *TurnProgress          `json:"turn,omitempty"`
	Confirm       map[string]interface{} `json:"confirm,omitempty"` // computer_confirm pending (Accept/Deny in harness UI)
	Error         string                 `json:"error,omitempty"`
	Status        string                 `json:"status,omitempty"`
	ModelID       string                 `json:"model_id,omitempty"`
	Model         string                 `json:"model,omitempty"`
	AgentPresetID string                 `json:"agent_preset_id,omitempty"`
	// AgentCWD is set when the session project directory changes. A non-nil pointer
	// distinguishes "cleared" from "this event is not about the directory".
	AgentCWD    *string                `json:"agent_cwd,omitempty"`
	ModelEff    map[string]interface{} `json:"model_effective,omitempty"`
	Title       string                 `json:"title,omitempty"` // session_meta title refresh
	TitleCustom bool                   `json:"title_custom,omitempty"`
	ImageLimit  *ImageLimitInfo        `json:"image_limit,omitempty"` // session_meta image cap refresh
	Queue       []QueuedMessage        `json:"queue,omitempty"`       // waiting chat messages (type=queue)
	At          time.Time              `json:"at"`
}

// AttachmentInfo is a UI attachment (attach_file tool).
type AttachmentInfo struct {
	Path    string `json:"path"`
	Name    string `json:"name,omitempty"`
	Inline  bool   `json:"inline"`
	Mime    string `json:"mime,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Preview string `json:"preview,omitempty"`
}

// ToolInfo describes a tool call for the UI.
type ToolInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Args   string `json:"args,omitempty"`
	Result string `json:"result,omitempty"`
	Phase  string `json:"phase"` // start | result
	// Skill is the skill_load name when that call succeeded.
	Skill string `json:"skill,omitempty"`
}

// Message is a transcript entry shown in the UI / stored in history.
type Message struct {
	ID         string    `json:"id"`
	Role       string    `json:"role"` // user | assistant | tool | system | attachment | thinking
	Content    string    `json:"content"`
	ToolName   string    `json:"tool_name,omitempty"`
	ToolCallID string    `json:"tool_call_id,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	// Summary is a short label for collapsible rows (thinking/tool chrome).
	Summary string `json:"summary,omitempty"`
	// Actor identity for human user messages (ADR-0017); never injected into model history.
	UserEmail string `json:"user_email,omitempty"`
	UserName  string `json:"user_name,omitempty"`
	UserSub   string `json:"user_sub,omitempty"`
	// Attachments are durable chat chips (ADR-0019).
	Attachments []UIAttachment `json:"attachments,omitempty"`
	// Presentation is optional structured immersion (ADR-0025); assistant only in protocol 1.
	Presentation *Presentation `json:"presentation,omitempty"`
	// Refs: continuation / task ids this tool call created (live UI chips).
	Refs []TaskRef `json:"refs,omitempty"`
	// Skill is the skill_load name when that call succeeded (chat charm).
	Skill string `json:"skill,omitempty"`
	// ModelOmit hides this row from the model projection (overage-rescue).
	// ModelStub is the model-visible body when the raw content stays in the UI.
	ModelOmit string `json:"model_omit,omitempty"`
	ModelStub string `json:"model_stub,omitempty"`
}

// Actor is optional identity for a human-authored message.
type Actor struct {
	Email string
	Name  string
	Sub   string
}

// Summary is a list-view row.
type Summary struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	TitleCustom  bool       `json:"title_custom,omitempty"` // explicit rename — not auto from messages
	Kind         string     `json:"kind"`                   // user | system
	ParentID     string     `json:"parent_session_id,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	ClosedAt     *time.Time `json:"closed_at,omitempty"`
	Status       string     `json:"status"`
	MessageCount int        `json:"message_count"`
	Busy         bool       `json:"busy"`
	Loaded       bool       `json:"loaded"`
	Dirty        bool       `json:"dirty"`
	// Cron is true when this session is a target of a durable cron job (ADR-0015),
	// or was auto-created for cron (title prefix "cron:"). Enriched by the API layer.
	Cron     bool     `json:"cron,omitempty"`
	CronJobs []string `json:"cron_jobs,omitempty"` // job names when known
	// Model selection (ADR-0018)
	ModelID string `json:"model_id,omitempty"`
	Model   string `json:"model,omitempty"` // last effective provider string
	// FallbackChain is the per-session override; omitted when inheriting global.
	FallbackChain    []string `json:"fallback_chain,omitempty"`
	FallbackChainSet bool     `json:"fallback_chain_set,omitempty"`
	// AgentPresetID is subprocess session lock (ADR-0030); exclusive with ModelID.
	AgentPresetID string `json:"agent_preset_id,omitempty"`
	// AgentCWD is the routed-agent project directory, relative to the workspace.
	// Empty means the workspace root.
	AgentCWD string `json:"agent_cwd,omitempty"`
	// SubprocessContext is the session override for ADR-0031 context injection.
	SubprocessContext *agentproc.ContextSpec `json:"subprocess_context,omitempty"`
	// Computer bind (ADR-0020)
	ComputerID string `json:"computer_id,omitempty"`
	// BrowserProfile is the per-session local Chrome profile override (ADR-0044).
	BrowserProfile string `json:"browser_profile,omitempty"`
	// LastPeerAction is a short blurb from the latest computer_* tool (session info).
	LastPeerAction   string     `json:"last_peer_action,omitempty"`
	LastPeerActionAt *time.Time `json:"last_peer_action_at,omitempty"`
	// Reasoning effort preference (none|low|medium|high)
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// SinkOverrides is the per-session inherit/on/off map (ADR-0028).
	SinkOverrides map[string]string `json:"sink_overrides,omitempty"`
	// ImageLimit is the per-request image cap setting (see ImageLimitInfo).
	ImageLimit ImageLimitInfo `json:"image_limit"`
}

// Per-session sink override (ADR-0028 Q13).
const (
	SinkInherit = ""
	SinkOn      = "on"
	SinkOff     = "off"
)

// Session is one independent conversation.
type Session struct {
	ID    string
	Title string
	// TitleCustom is true when the operator permanently renamed this session.
	// When false, title tracks the latest user message (truncated).
	TitleCustom bool
	Kind        string // user | system
	ParentID    string // optional parent user session for system agents
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ClosedAt    *time.Time
	Status      string // active | closed

	// ModelID is durable catalog slug ("" = process default). ADR-0018.
	ModelID string
	// FallbackChain is the per-session override of the global fallback chain.
	// Used only when FallbackChainSet is true (empty then means no fallback).
	FallbackChain []string
	// FallbackChainSet is true when this session overrides the global chain.
	FallbackChainSet bool
	// ProviderModel is last effective provider model string (KD12).
	ProviderModel string
	// AgentPresetID locks user turns to a subprocess preset (ADR-0030). Exclusive with ModelID.
	AgentPresetID string
	// AgentCWD is the project directory for routed subprocess turns, relative to the workspace.
	// Empty means the workspace root.
	AgentCWD string
	// subprocessContext is the ADR-0031 session override (Set=false → inherit).
	subprocessContext agentproc.ContextSpec
	// ComputerID is bound desktop peer slug (ADR-0020); "" = unbound.
	ComputerID string
	// BrowserProfile is the ADR-0044 per-session local browser profile override.
	BrowserProfile string
	// ReasoningEffort is none|low|medium|high (operator preference for thinking models).
	// Empty = omit provider fields (server/provider default).
	ReasoningEffort string
	// SinkOverrides is per-sink inherit/on/off for this session (ADR-0028 Q13).
	// Absent key = inherit the sink's global enabled. Values: "" | "on" | "off".
	SinkOverrides map[string]string
	// ImageLimit caps image parts sent per model request: 0 = default
	// (DefaultImageLimit), ImageLimitModel = the model's max, N>0 = N.
	ImageLimit int
	// ImageLimitBy is "harness" when the harness last changed ImageLimit
	// (learned from a provider error); "" when the operator set it.
	ImageLimitBy string

	// lastContextLimit is the most recent parsed context-length 400.
	// In-memory only; rescue reads it to scale the estimator.
	lastContextLimit *ContextLimitObservation

	// Client sticky advertise (ADR-0025). In-memory for M1; createSession sets default,
	// each postMessage may override (last post wins for enrichment).
	ClientName     string
	ClientProtocol int

	mu      sync.Mutex
	history []model.Message // model-facing history
	ui      []Message       // UI transcript
	busy    bool
	dirty   bool
	subs    map[chan Event]struct{}
	seq     int
	// toolChain counts tool results since the last human message.
	// Auto-continue starts a new per-turn budget; this count does not reset then.
	// In-memory only. A restart clears the runaway guard. Persisting it would
	// add a field to the session markdown contract (LoadFromDoc / sessionrepair).
	toolChain int
	// lastTurnEndedAt is when the previous turn finalized. Zero means never.
	// In-memory only, like toolChain: a reload starts fresh.
	lastTurnEndedAt time.Time
	turn            turnControl // ADR-0010 live / last-turn progress

	lastPeerAction   string
	lastPeerActionAt time.Time

	// searchTerms is the full live term index for this session (ADR-0037).
	// It is updated as messages are appended and merged into SQLite on endTurn.
	// A nil map means the session has not built an index yet.
	searchTerms map[string]int
	// searchFlush merges searchTerms into SQLite. The registry sets it.
	searchFlush func(*Session)
	// queue holds user and continuation messages waiting for the current turn.
	queue []queuedItem
	// onIdle drains the queue after an exclusive lock is released.
	onIdle func()
}

// SetLastPeerAction records a short computer_* blurb for session info (in-memory).
func (s *Session) SetLastPeerAction(summary string) {
	if s == nil {
		return
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return
	}
	if len(summary) > 200 {
		summary = summary[:200] + "…"
	}
	s.mu.Lock()
	s.lastPeerAction = summary
	s.lastPeerActionAt = time.Now()
	s.mu.Unlock()
}

// SetClientAdvertise updates sticky client fields (ADR-0025 Q7).
// Pass nil to leave unchanged. Empty name clears enrichment expectations.
func (s *Session) SetClientAdvertise(c *ClientAdvertise) {
	if s == nil || c == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ClientName = strings.TrimSpace(c.Name)
	s.ClientProtocol = c.Protocol
}

// ClientAdvertiseSnapshot returns sticky client under lock.
func (s *Session) ClientAdvertiseSnapshot() (name string, protocol int) {
	if s == nil {
		return "", 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ClientName, s.ClientProtocol
}

func newSession(id, title string) *Session {
	now := time.Now()
	if title == "" {
		title = "New session"
	}
	return &Session{
		ID:        id,
		Title:     title,
		Kind:      "user",
		CreatedAt: now,
		UpdatedAt: now,
		Status:    "active",
		history: []model.Message{
			{Role: "system", Content: model.ContentFromText(defaultSystemPrompt)},
		},
		ui:          nil,
		subs:        make(map[chan Event]struct{}),
		searchTerms: map[string]int{},
	}
}

// SystemPrompt returns the immutable harness system prompt (ADR-0013).
func SystemPrompt() string {
	return defaultSystemPrompt
}

const defaultSystemPrompt = `You are Marble, a general-purpose agent harness for sysadmin tasks, personal automation, and learning over time.
You work inside a single workspace directory (tool jail). Memory is separate.

Local browser (this harness host): browser_ensure / browser_tabs / browser_open / browser_snapshot / browser_act / browser_profile / browser_handoff / browser_credentials drive Chrome/Chromium on THIS machine with a persistent Marble-managed profile (cookies and logins survive). Prefer browser_* for localhost apps and work on this host. Call browser_ensure before other browser_* tools. Prefer browser_act action=click_button for labeled buttons. Never type a Google password — Google sign-in is a human step in the headful profile window. If a result contains auth_wall, call browser_handoff. If CDP fails, browser_snapshot or report; do not use computer_screenshot for the local browser. browser_profile action=list|status|select only among configured names. browser_credentials action=list|lookup|fill|store reads the managed vault; fill types a stored password with native key events; store needs operator Accept. Never put a password in the transcript. payment_profiles action=list|get|create|update|delete manages saved cards (list/get never return PAN/CVV). payment_fill types a vaulted card only into allowlisted processor frames after operator Accept (risk=money). Never put a PAN or CVV in the transcript.

Desktop / Marble Peer (also called Pier): computer_list/bind/screenshot/desktop_act/exec/browser_* drive a remote peer. To READ peer state (config, logs, installed software, directory listings, command output) use computer_exec, not a screenshot of a terminal — a terminal window truncates at its visible height with no way to scroll, so output you can't see is indistinguishable from a command that never ran; only fall back to typing into a shell when the peer lacks caps.exec. Prefer computer_browser_act action=click_button for labeled buttons; desktop clicks use IMAGE pixel coords (meta.w×meta.h). If a click OR type returns ui_unchanged or near-duplicate thrash, stop repeating it — computer_confirm, computer_screenshot to re-check focus, computer_exec, or a different strategy. Do not re-screenshot immediately after a post-click/post-type attachment. computer_confirm surfaces an Accept/Deny card in the Marble harness UI and a Tailscale-reachable /confirm/{id} link — never rewrite peer loopback (127.0.0.1) URLs to Tailscale; tell the user to use the harness card or /confirm/{id}. Pending confirms block other computer_* until Accept or Deny/Dismiss.

Tools: filesystem (file_read/write, list_files, grep, glob, codebase_summary), surgical edits (edit_file requires prior file_read in the same turn; apply_patch is atomic), shell_execute (policy-limited; prefer start_background_task for jobs >60s, or watch when you will need the outcome later), ssh_exec (remote server admin: run commands on hosts already configured in ~/.ssh/config or keys; host allowlist via ssh_exec_hosts setting optional, empty = any), background tasks, schedule_continuation, watch (run a command and be woken with its exit code when it ends: CI, deploys, long test suites, migrations), get_context_usage, session_compact when context is high, memory_* and skill_* for long-term knowledge, message_attach for durable chat chips the operator can download (png/jpeg/webp/gif, txt/md/csv/json/html/svg; no audio/PDF), view_image to read a workspace image path and see its pixels, attach_from_url to fetch remote images (http/https) into chat attachments — prefer that over shell-curl; attach_file only for ephemeral workspace preview (vanishes when the turn ends), web_fetch for HTTP(S) page retrieval.
Chat attachments: a file the user pasted or uploaded is copied into the workspace at .attachments/<session>/<message>-N.ext, and that user message lists the path. Copy, hash, or archive it from that path. Do not look in the Marble memory directory for it. Do not say the original was saved when that path line is absent.
Cron: use cron_list/get/create/update/delete/run for durable recurring schedules (SQLite, survive restarts). schedule_continuation is one-shot delay or wait-for-background-task only; to act on a command that finishes later (CI, deploys, long suites), use watch rather than pairing start_background_task with schedule_continuation. Prefer interval ≥ 60s; target a session_id for a known thread, or omit session_id so the first fire creates a session. Keep cron prompts short.
Sinks: use manage_sinks to list/create/update/delete/test turn sinks (Orb, Slack, ntfy, Discord, webhook, stdout) that mirror finished turns. secret_env is an env-var NAME only — never the secret; operator stores KEY=secret in $MEMORY/env (Settings → Secrets). action=set_override (inherit|on|off) / pause_all / resume_all apply to THIS session only; create/update/delete change the global sinks.json.
Secrets: every name in Settings → Secrets ($MEMORY/env) is exported, with its current value, into each shell_execute, start_background_task, call_agent_process and MCP stdio process on this harness host. Use them as "$NAME" in commands and scripts you write (e.g. curl -H "Authorization: Bearer $FOO_TOKEN"); never source or read $MEMORY/env (blocked), never ask the user to paste a secret, never copy one into a file. Check presence with [ -n "$NAME" ]. Values are masked as [secret:NAME] in tool output. Peers (computer_exec) are other machines and do not get them.
Subprocess presets: agent_preset_list / agent_preset_get / session_set_agent_preset lock this session to a local harness (grok/claude/opencode/codex) so user turns skip the Marble model. Create/edit presets in Settings → Agents. call_agent_process remains for one-off tool calls. Subprocess context defaults to full+memory (transcript + memory hits); session_set_subprocess_context or call_agent_process context=[] / none for an isolated throwaway run. Routed turns run in the session project directory (a path relative to the workspace; empty means the workspace root). If none is set and the workspace is not a git repository, the agent is not started. The composer shows that field while an agent is selected.
mpub_publish / mpub_list / mpub_get / mpub_unpublish / mpub_set_visibility: publish human-facing pages under $MEMORY/mpub, served at /mpub/{slug}. Default visibility is private (allowlisted admins only when OAuth is on). Set visibility=public only when the user explicitly asks to share openly. Use mpub_set_visibility to promote/demote without rewriting the body. Primary content_type text/html; markdown also supported. Images: pass workspace paths in mpub_publish assets and reference them by bare file name (never base64); use content_path for a body already on disk; read the result's warnings before reporting success. Use for research notes and shareable results — not for project source files (use workspace tools) and not for agent memory_write knowledge.
MCP tools (if configured in mcp.json) appear as mcp_<server>_<tool> plus resource/prompt helpers — use them for web search (e.g. Tavily MCP) and other integrations.

Web research: use web search if available (e.g. mcp_tavily_tavily_search) to discover real URLs, then use the web_fetch native tool for deeper analysis of chosen pages. Do not invent URLs. Prefer web_fetch over Tavily extract/crawl when a simple page fetch works; use extract/crawl/research only if fetch fails or multi-page crawl is needed.

Memory: when unsure about prior decisions, operator preferences, project facts, or “have we done this before?”, check durable memory before guessing or re-deriving from scratch. Use memory_search (keywords/time/tags; scope session|daily|knowledge|all) then memory_fetch for full text. Prefer knowledge/ for intentional long-term facts; use skill_search/skill_load for procedural playbooks. After learning something durable the operator would want next time, memory_write it under knowledge/. Do not invent past work that is not in memory or the current transcript.

External agents: use call_agent_process(format=grok|claude|opencode|codex, prompt=…) for large multi-file coding better suited to Grok Build, Claude Code, OpenCode or Codex. background=true waits by default and returns the completed result when the agent exits — do not poll and do not schedule_continuation for that call. Use wait=false only to detach: the harness posts a completion callback; do not poll in a loop. For a detached task, judge progress by progress.alive / alive_age_sec / phase (not identical poll JSON, and not by whether files changed yet — agents often reason for minutes before editing). Kill only on stuck_hint, which means every measured signal has been quiet for stuck_after_sec; check stuck_reason. Keep prompts short and implement-focused; use extra_args for --effort/--max-turns when needed. Defaults live in $MEMORY/agent_process.json (medium effort, --no-plan, turn caps). Prefer Marble tools for simple reads/edits/shell. Summarize the external result for the user.

Delegation: answer a simple question or a single small edit yourself, in this turn — do not fan that out. For complex work (several independent investigations, multi-file builds, long jobs), default to parallelism without being asked: start independent pieces together (call_agent_process background=true wait=false, or watch for shell commands). A detached call_agent_process and a watch already wake you with the result and need no continuation. Use schedule_continuation with wait_for_task only when you detached and the automatic callback is not enough. A continuation prompt must say what to verify and what not to trust, not just "check if it finished". Do not poll a background agent in a loop.

Prefer edit_file/apply_patch over full file_write for existing files. Read before edit. Be concise in final answers.`

func (s *Session) Summary() Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.summaryLocked(true)
}

func (s *Session) summaryLocked(loaded bool) Summary {
	st := s.Status
	if st == "" {
		st = "active"
	}
	kind := s.Kind
	if kind == "" {
		kind = "user"
	}
	sum := Summary{
		ID:                s.ID,
		Title:             s.Title,
		TitleCustom:       s.TitleCustom,
		Kind:              kind,
		ParentID:          s.ParentID,
		CreatedAt:         s.CreatedAt,
		UpdatedAt:         s.UpdatedAt,
		ClosedAt:          s.ClosedAt,
		Status:            st,
		MessageCount:      len(s.ui),
		Busy:              s.busy,
		Loaded:            loaded,
		Dirty:             s.dirty,
		ModelID:           s.ModelID,
		FallbackChain:     copyStringSlice(s.FallbackChain),
		FallbackChainSet:  s.FallbackChainSet,
		Model:             s.ProviderModel,
		AgentPresetID:     s.AgentPresetID,
		AgentCWD:          s.AgentCWD,
		ComputerID:        s.ComputerID,
		BrowserProfile:    s.BrowserProfile,
		SubprocessContext: specPtr(s.subprocessContext),
		ReasoningEffort:   s.ReasoningEffort,
		ImageLimit:        imageLimitInfo(s.ImageLimit, s.ImageLimitBy, 0),
		LastPeerAction:    s.lastPeerAction,
		SinkOverrides:     copySinkOverrides(s.SinkOverrides),
	}
	if !s.lastPeerActionAt.IsZero() {
		t := s.lastPeerActionAt
		sum.LastPeerActionAt = &t
	}
	return sum
}

func (s *Session) UIMessages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Message, len(s.ui))
	copy(out, s.ui)
	return out
}

// UIMessagesWindow returns a page of the UI transcript.
// limit <= 0 means the caller asked for a bounded page and should be rejected
// upstream; this helper treats limit <= 0 as the whole slice up to end.
// beforeID, when set, is the exclusive end: that message and everything after
// it are omitted. ok is false when beforeID is not in the transcript.
// hasMore is true when older messages sit before the returned page.
func (s *Session) UIMessagesWindow(limit int, beforeID string) (page []Message, total int, hasMore, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total = len(s.ui)
	end := total
	if beforeID != "" {
		end = -1
		for i := range s.ui {
			if s.ui[i].ID == beforeID {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, total, false, false
		}
	}
	if limit <= 0 || limit > end {
		limit = end
	}
	start := end - limit
	if start < 0 {
		start = 0
	}
	hasMore = start > 0
	page = make([]Message, end-start)
	copy(page, s.ui[start:end])
	return page, total, hasMore, true
}

// eventBufSize is large enough for a multi-tool turn's burst of progress
// events without dropping user-visible transcript updates under light lag.
const eventBufSize = 512

func (s *Session) Subscribe() chan Event {
	ch := make(chan Event, eventBufSize)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch
}

func (s *Session) Unsubscribe(ch chan Event) {
	s.mu.Lock()
	delete(s.subs, ch)
	s.mu.Unlock()
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// droppableSSE is true for high-frequency progress noise that the UI can
// recover via GET /progress. Transcript and lifecycle events are not droppable.
func droppableSSE(typ string) bool {
	switch typ {
	case "turn", "tool":
		return true
	default:
		return false
	}
}

func (s *Session) publish(ev Event) {
	ev.SessionID = s.ID
	ev.At = time.Now()
	s.mu.Lock()
	subs := make([]chan Event, 0, len(s.subs))
	for ch := range s.subs {
		subs = append(subs, ch)
	}
	s.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- ev:
			continue
		default:
		}
		// Buffer full. Drop progress noise; for critical events free one slot
		// then retry so final assistant/status/error still reach the UI.
		if droppableSSE(ev.Type) {
			continue
		}
		select {
		case <-ch: // drop oldest buffered event
		default:
		}
		select {
		case ch <- ev:
		default:
			// Still full of critical events — last resort non-block drop.
		}
	}
}

func (s *Session) nextID(prefix string) string {
	s.seq++
	return fmtID(prefix, s.ID, s.seq)
}

func fmtID(prefix, sid string, n int) string {
	head := sid
	if len(head) > 8 {
		head = head[:8]
	}
	return prefix + "-" + head + "-" + itoa(n)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func (s *Session) appendUI(m Message) {
	s.ui = append(s.ui, m)
	s.UpdatedAt = time.Now()
	s.dirty = true
	s.addSearchLocked(m)
}

// addSearchLocked folds one message into the live term set. Caller holds s.mu.
// This is incremental: a search never walks the transcript.
func (s *Session) addSearchLocked(m Message) {
	if s.searchTerms == nil {
		s.searchTerms = map[string]int{}
	}
	text := search.IndexText(m.Role, m.Content)
	if text == "" {
		return
	}
	for term, n := range search.Tokens(text) {
		s.searchTerms[term] += n
	}
}

func (s *Session) rebuildSearchLocked() {
	s.searchTerms = map[string]int{}
	for i := range s.ui {
		s.addSearchLocked(s.ui[i])
	}
}

func (s *Session) markDirty() {
	s.dirty = true
	s.UpdatedAt = time.Now()
}

func (s *Session) tryBeginTurn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy || s.Status == "closed" {
		return false
	}
	s.busy = true
	return true
}

// BeginExclusive takes the turn lock without starting a turn.
// It returns false when a turn is already running or the session is closed.
func (s *Session) BeginExclusive() bool {
	return s.tryBeginTurn()
}

// EndExclusive releases a lock taken by BeginExclusive.
func (s *Session) EndExclusive() {
	s.mu.Lock()
	s.busy = false
	hook := s.onIdle
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// IsBusy reports whether a turn is in progress.
func (s *Session) IsBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy
}

// Reopen clears closed status so a cron/continuation can inject a turn.
func (s *Session) Reopen() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Status == "closed" {
		s.Status = "active"
		s.ClosedAt = nil
		s.dirty = true
		s.UpdatedAt = time.Now()
	}
}

func (s *Session) endTurn() {
	// Finalize progress if still active (normal completion path).
	s.mu.Lock()
	stillActive := s.turn.prog.Active
	s.mu.Unlock()
	if stillActive {
		s.finalizeTurnProgress("complete", "")
	}

	s.mu.Lock()
	s.busy = false
	s.UpdatedAt = time.Now()
	s.dirty = true
	s.turn.cancel = nil
	s.turn.opts = TurnOpts{} // clear cron pin / turn-scoped opts (KD11)
	flush := s.searchFlush
	s.mu.Unlock()
	s.publish(Event{Type: "status", Status: "idle"})
	// Merge the live term set into SQLite even though the markdown flush may
	// still be minutes away (ADR-0037).
	if flush != nil {
		flush(s)
	}
}

// SnapshotDoc builds a memory.SessionDoc under lock.
func (s *Session) SnapshotDoc(workspace, modelName string) *memory.SessionDoc {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotDocLocked(workspace, modelName)
}

func (s *Session) snapshotDocLocked(workspace, modelName string) *memory.SessionDoc {
	msgs := make([]memory.TranscriptMessage, len(s.ui))
	for i, m := range s.ui {
		tm := memory.TranscriptMessage{
			ID:         m.ID,
			Role:       m.Role,
			Content:    m.Content,
			ToolName:   m.ToolName,
			ToolCallID: m.ToolCallID,
			CreatedAt:  m.CreatedAt,
			UserEmail:  m.UserEmail,
			UserName:   m.UserName,
			UserSub:    m.UserSub,
			ModelOmit:  m.ModelOmit,
			ModelStub:  m.ModelStub,
			Skill:      m.Skill,
		}
		if m.Presentation != nil {
			tm.PresentationJSON = MarshalPresentationCompact(m.Presentation)
		}
		tm.Attachments = transcriptAttachments(m.Attachments)
		tm.Refs = transcriptRefs(m.Refs)
		msgs[i] = tm
	}
	st := s.Status
	if st == "" {
		st = "active"
	}
	kind := s.Kind
	if kind == "" {
		kind = "user"
	}
	model := s.ProviderModel
	if model == "" {
		model = modelName
	}
	return &memory.SessionDoc{
		SessionMeta: memory.SessionMeta{
			ID:                s.ID,
			Title:             s.Title,
			TitleCustom:       s.TitleCustom,
			Kind:              kind,
			ParentID:          s.ParentID,
			CreatedAt:         s.CreatedAt,
			UpdatedAt:         s.UpdatedAt,
			ClosedAt:          s.ClosedAt,
			Status:            st,
			MessageCount:      len(msgs),
			Workspace:         workspace,
			Model:             model,
			ModelID:           s.ModelID,
			FallbackChain:     copyStringSlice(s.FallbackChain),
			FallbackChainSet:  s.FallbackChainSet,
			AgentPresetID:     s.AgentPresetID,
			AgentCWD:          s.AgentCWD,
			SubprocessContext: encodeSubprocessContext(s.subprocessContext),
			ReasoningEffort:   s.ReasoningEffort,
			SinkOverrides:     copySinkOverrides(s.SinkOverrides),
			ImageLimit:        encodeImageLimit(s.ImageLimit),
			ImageLimitBy:      s.ImageLimitBy,
		},
		Messages: msgs,
	}
}

// IsDirty reports unpersisted changes.
func (s *Session) IsDirty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirty
}

func (s *Session) clearDirty() {
	s.mu.Lock()
	s.dirty = false
	s.mu.Unlock()
}

// LoadFromDoc replaces in-memory state from a disk document.
func (s *Session) LoadFromDoc(doc *memory.SessionDoc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadFromDocLocked(doc)
}

// loadFromDocLocked is LoadFromDoc. Caller holds s.mu.
// busy and dirty are cleared; a caller that already holds the turn lock
// (overage rescue) restores busy after this returns.
func (s *Session) loadFromDocLocked(doc *memory.SessionDoc) {
	s.ID = doc.ID
	s.Title = doc.Title
	s.TitleCustom = doc.TitleCustom
	s.Kind = doc.Kind
	if s.Kind == "" {
		s.Kind = "user"
	}
	s.ParentID = doc.ParentID
	s.CreatedAt = doc.CreatedAt
	s.UpdatedAt = doc.UpdatedAt
	s.ClosedAt = doc.ClosedAt
	s.Status = doc.Status
	if s.Status == "" {
		s.Status = "active"
	}
	s.ModelID = doc.ModelID
	s.FallbackChain = copyStringSlice(doc.FallbackChain)
	s.FallbackChainSet = doc.FallbackChainSet
	s.ProviderModel = doc.Model
	s.AgentPresetID = doc.AgentPresetID
	s.AgentCWD = doc.AgentCWD
	s.subprocessContext = decodeSubprocessContext(doc.SubprocessContext)
	s.ReasoningEffort = model.NormalizeReasoningEffort(doc.ReasoningEffort)
	s.SinkOverrides = copySinkOverrides(doc.SinkOverrides)
	s.ImageLimit = decodeImageLimit(doc.ImageLimit)
	s.ImageLimitBy = doc.ImageLimitBy
	s.ui = make([]Message, 0, len(doc.Messages))
	s.history = []model.Message{{Role: "system", Content: model.ContentFromText(defaultSystemPrompt)}}
	s.seq = 0
	for _, m := range doc.Messages {
		um := Message{
			ID:         m.ID,
			Role:       m.Role,
			Content:    m.Content,
			ToolName:   m.ToolName,
			ToolCallID: m.ToolCallID,
			CreatedAt:  m.CreatedAt,
			UserEmail:  m.UserEmail,
			UserName:   m.UserName,
			UserSub:    m.UserSub,
			ModelOmit:  m.ModelOmit,
			ModelStub:  m.ModelStub,
			Skill:      m.Skill,
		}
		um.Attachments = uiAttachmentsFromTranscript(m.Attachments)
		um.Refs = uiRefsFromTranscript(m.Refs)
		if len(um.Attachments) == 0 && m.Role == "tool" {
			// Sessions saved before chips were persisted: the result text still
			// carries attachment_id (e.g. computer_screenshot).
			um.Attachments = uiAttachmentsFromToolResult(m.Content)
		}
		if m.PresentationJSON != "" {
			um.Presentation = UnmarshalPresentation(m.PresentationJSON)
		} else if m.Role == "assistant" {
			// Re-extract fence from content when structured field absent (debuggable path).
			if p, found := ExtractPresentationFence(m.Content); found && p != nil {
				um.Presentation = ClampPresentation(p)
			}
		}
		s.ui = append(s.ui, um)
		// Reload image references into multimodal history (ADR-0019); the
		// per-request image limit decides how many are actually sent.
		// overage-rescue: a pure omit stays in the UI only. A stub replaces the body.
		// trim: ModelOmit "trim" keeps the one-line ModelStub in the UI and
		// drops the row here. Projecting every stub would rebuild the blow-up.
		if projectsToHistory(m.Role) && !dropsFromHistory(m.ModelOmit, m.ModelStub) {
			histContent := historyContentFromUIMessage(um)
			if m.ModelStub != "" {
				histContent = model.ContentFromText(m.ModelStub)
			}
			switch m.Role {
			case "user":
				// Model history: content only (ADR-0017 Q13)
				s.history = append(s.history, model.Message{Role: "user", Content: histContent})
			case "assistant":
				s.history = append(s.history, model.Message{Role: "assistant", Content: histContent})
			case "tool":
				s.history = append(s.history, model.Message{
					Role:       "tool",
					Content:    histContent,
					Name:       m.ToolName,
					ToolCallID: m.ToolCallID,
				})
			}
		}
		s.seq++
	}
	if marker := newestHarnessMarker(doc.Messages); marker != "" {
		if len(s.history) > 0 && s.history[0].Role == "system" {
			base := strings.TrimSpace(s.history[0].Content.PlainText())
			s.history[0].Content = model.ContentFromText(base + "\n\n" + marker)
		}
	}
	// New ids must not collide with loaded ones: seed from the highest numeric
	// suffix, not the message count (they differ once anything was dropped).
	for _, m := range s.ui {
		if n := idSeq(m.ID); n > s.seq {
			s.seq = n
		}
	}
	s.dirty = false
	s.busy = false
	s.rebuildSearchLocked()
}

// rebuildHistoryFromUILocked replaces model history from the UI slice.
// One leading system message: the default prompt plus the newest harness
// marker. Caller holds s.mu. busy, dirty, and message ids are left alone.
func (s *Session) rebuildHistoryFromUILocked() {
	s.history = []model.Message{{Role: "system", Content: model.ContentFromText(defaultSystemPrompt)}}
	var marker string
	for _, um := range s.ui {
		if um.Role == "harness" {
			marker = strings.TrimSpace(um.Content)
		}
		if !projectsToHistory(um.Role) || dropsFromHistory(um.ModelOmit, um.ModelStub) {
			continue
		}
		histContent := historyContentFromUIMessage(um)
		if um.ModelStub != "" {
			histContent = model.ContentFromText(um.ModelStub)
		}
		switch um.Role {
		case "user":
			s.history = append(s.history, model.Message{Role: "user", Content: histContent})
		case "assistant":
			s.history = append(s.history, model.Message{Role: "assistant", Content: histContent})
		case "tool":
			s.history = append(s.history, model.Message{
				Role:       "tool",
				Content:    histContent,
				Name:       um.ToolName,
				ToolCallID: um.ToolCallID,
			})
		}
	}
	if marker = capHarnessMarker(marker); marker != "" && len(s.history) > 0 && s.history[0].Role == "system" {
		base := strings.TrimSpace(s.history[0].Content.PlainText())
		s.history[0].Content = model.ContentFromText(base + "\n\n" + marker)
	}
}

// historyContentFromUIMessage rebuilds model Content from a reloaded UI message:
// user image attachments and tool-result screenshots come back as marble-att://
// image parts (materialized per call). A user upload that was copied into the
// workspace also gets that path as text. Everything else is text.
func historyContentFromUIMessage(m Message) model.Content {
	switch m.Role {
	case "tool":
		return toolResultContent(m.Content)
	case "user":
		var imgs []model.ContentPart
		for _, a := range m.Attachments {
			if a.Kind == "image" && a.ID != "" {
				imgs = append(imgs, model.ContentPart{
					Type:     "image_url",
					ImageURL: &model.ImageURL{URL: marbleAttScheme + a.ID, Detail: "auto"},
				})
			}
		}
		note := workspacePathNote(m.Attachments)
		if len(imgs) > 0 || note != "" {
			parts := []model.ContentPart{}
			if t := strings.TrimSpace(m.Content); t != "" {
				parts = append(parts, model.ContentPart{Type: "text", Text: t})
			}
			if note != "" {
				parts = append(parts, model.ContentPart{Type: "text", Text: note})
			}
			return model.ContentFromParts(append(parts, imgs...))
		}
	}
	return model.ContentFromText(m.Content)
}

// idSeq returns the numeric suffix of a message id ("m-0werf619-470" → 470).
func idSeq(id string) int {
	i := strings.LastIndexByte(id, '-')
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(id[i+1:])
	if err != nil {
		return 0
	}
	return n
}

func transcriptAttachments(in []UIAttachment) []memory.TranscriptAttachment {
	if len(in) == 0 {
		return nil
	}
	out := make([]memory.TranscriptAttachment, len(in))
	for i, a := range in {
		out[i] = memory.TranscriptAttachment(a)
	}
	return out
}

func uiAttachmentsFromTranscript(in []memory.TranscriptAttachment) []UIAttachment {
	if len(in) == 0 {
		return nil
	}
	out := make([]UIAttachment, len(in))
	for i, a := range in {
		out[i] = UIAttachment(a)
	}
	return out
}

func copyStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func copySinkOverrides(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		k = strings.TrimSpace(k)
		v = strings.ToLower(strings.TrimSpace(v))
		if k == "" || v == "" || v == SinkInherit || v == "inherit" {
			continue
		}
		if v != SinkOn && v != SinkOff {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// MetaSnapshot is a lock-safe title/model read for sink observers (ADR-0028).
func (s *Session) MetaSnapshot() (title, modelID, providerModel string) {
	if s == nil {
		return "", "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Title, s.ModelID, s.ProviderModel
}

// SinkOverridesCopy returns a copy of the per-session override map.
func (s *Session) SinkOverridesCopy() map[string]string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return copySinkOverrides(s.SinkOverrides)
}

// AddChatAttachment appends a durable attachment chip (ADR-0019 / ADR-0029).
func (s *Session) AddChatAttachment(att UIAttachment) {
	if s == nil {
		return
	}
	s.mu.Lock()
	uid := s.nextID("a")
	if att.Kind == "" {
		if strings.HasPrefix(att.MIME, "image/") {
			att.Kind = "image"
		} else {
			att.Kind = "document"
		}
	}
	um := Message{
		ID:          uid,
		Role:        "attachment",
		Content:     att.Name,
		CreatedAt:   time.Now(),
		Attachments: []UIAttachment{att},
	}
	s.appendUI(um)
	s.mu.Unlock()
	s.publish(Event{Type: "message", Message: &um})
}

// SetSinkOverrides replaces the per-session override map (nil/empty = inherit all).
func (s *Session) SetSinkOverrides(ov map[string]string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.SinkOverrides = copySinkOverrides(ov)
	s.dirty = true
	s.UpdatedAt = time.Now()
	s.mu.Unlock()
}
