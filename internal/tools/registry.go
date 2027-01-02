package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"context"

	"github.com/rendicott/marble/internal/agentproc"
	"github.com/rendicott/marble/internal/bgtask"
	"github.com/rendicott/marble/internal/browser"
	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/continuation"
	"github.com/rendicott/marble/internal/cron"
	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/mcp"
	"github.com/rendicott/marble/internal/memsearch"
	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/peerhub"
	"github.com/rendicott/marble/internal/shellpolicy"
	"github.com/rendicott/marble/internal/watch"
)

// Attachment is emitted for UI rendering (attach_file / message_attach / attach_from_url).
type Attachment struct {
	Path      string `json:"path"`
	Name      string `json:"name,omitempty"`
	Inline    bool   `json:"inline"`
	Mime      string `json:"mime,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Preview   string `json:"preview,omitempty"`
	SourceURL string `json:"source_url,omitempty"`
	Alt       string `json:"alt,omitempty"`
	Credit    string `json:"credit,omitempty"`
}

// TurnContext is per-agent-turn state for tools that need session scope.
type TurnContext struct {
	SessionID   string
	SessionKind string // user | system
	ReadPaths   map[string]bool
	// Ctx is the turn cancel context (ADR-0010); shell/MCP should honor it.
	Ctx context.Context
	// LastScreenshotAt is set when computer_screenshot succeeds this turn.
	// Desktop clicks require a recent shot so x,y are vision-grounded.
	LastScreenshotAt time.Time
	// LastScreenshotHash is SHA256 hex of the last staged screenshot JPEG (ui_unchanged).
	LastScreenshotHash string
	// LastScreenshotAttID is the attachment id of the last staged screenshot.
	LastScreenshotAttID string
	// LastFocusedApp is the focused_app from the latest desktop result that
	// reported one (screenshot, click, type, or key). Empty until a peer does.
	LastFocusedApp string
	// Last click in image space (near-dup thrash).
	LastClickX, LastClickY int
	LastClickSet           bool
	// PostClickShotAt is when a post-click screenshot was staged (suppress redundant shots).
	PostClickShotAt time.Time
	// Retained-image window for the prompt the model is answering now.
	// The session loop sets these after applyImageLimit. A redundant
	// screenshot is skipped only when LastScreenshotAttID is still inside
	// this window; otherwise the model would be pointed at pixels it cannot see.
	RetainedWindowKnown  bool
	ImageLimitEffective  int // <=0 means unlimited
	RetainedImageIDs     map[string]bool
	RetainedUserImages   int // image parts kept in the latest user message
	AttachedSinceRequest []string
	// Thrash is ADR-0022 turn-scoped anti-repeat / escalate state.
	Thrash *ThrashState
	// ResultVisible reports whether an identical tool result is still in the model's
	// context (this round's prompt, or appended since). Set by the session loop; nil
	// disables unchanged-read stubs (repeat.go).
	ResultVisible func(content string) bool
	// callbacks set by session loop
	GetUsage     func() map[string]interface{}
	Compact      func(style string, keepLast int) (string, error)
	OnAttachment func(Attachment) // attach_file — ephemeral SSE (ADR-0005)
	// OnChatAttachment is durable chat attach (ADR-0019 message_attach); loop appendUI+message.
	OnChatAttachment func(Attachment)
	OnHarnessNote    func(string) // optional
	// AttachFromURLCalls counts attach_from_url invocations this turn (ADR-0029).
	AttachFromURLCalls int
	// ImageGenCalls counts generate_image invocations this turn (max 6).
	ImageGenCalls int
	// OnPeerConfirm notifies the session UI that a computer_confirm is waiting
	// (Accept/Deny from Marble harness, not only the peer machine).
	OnPeerConfirm func(confirm map[string]interface{})
	// OnPeerAction records a short summary for session info (last peer action).
	OnPeerAction   func(summary string)
	HistorySnippet func() string
	// HistoryTurns is the session transcript for subprocess context (ADR-0031).
	HistoryTurns func() []agentproc.TurnText
	// SubprocessContext returns the session-level context override (unset Set=false).
	SubprocessContext func() agentproc.ContextSpec
}

// Registry holds tool implementations and shared deps.
type Registry struct {
	Workspace      string
	Memory         string
	Addr           string // --addr for mpub public URLs
	MaxResultChars int

	Policy  *shellpolicy.Policy
	BG      *bgtask.Manager
	Cont    *continuation.Manager
	Cron    *cron.Manager
	Watch   *watch.Manager
	Browser *browser.Manager
	MCP     *mcp.Manager
	Agents  *agentproc.Manager
	// PaymentDB is marble.db for payment_profiles metadata (ADR-0045). PAN/CVV stay in the oscrypt vault.
	PaymentDB *db.DB

	// SinksExec is manage_sinks (ADR-0028). Wired from main to sink.Manager.ManageTool.
	SinksExec func(ctx context.Context, argsJSON, sessionID string) (string, error)

	// Shell timeouts from config (fallback if policy unset)
	ShellDefault time.Duration
	ShellMax     time.Duration

	// Model catalog helpers (ADR-0018) — wired from main
	ListModels              func() ([]map[string]interface{}, error)
	GetModel                func(id string) (map[string]interface{}, error)
	CreateModel             func(row db.ModelCatalogRow) (map[string]interface{}, error)
	UpdateModel             func(row db.ModelCatalogRow) (map[string]interface{}, error)
	SetSessionModel         func(sessionID, modelID string) (map[string]interface{}, error)
	GetFallbackChain        func() ([]string, error)
	SetFallbackChain        func(chain []string) ([]string, error)
	GetSessionFallbackChain func(sessionID string) (chain []string, set bool, err error)
	SetSessionFallbackChain func(sessionID string, chain []string, inherit bool) error
	// Agent presets (ADR-0030)
	ListAgentPresets            func() ([]map[string]interface{}, error)
	GetAgentPreset              func(id string) (map[string]interface{}, error)
	SetSessionAgentPreset       func(sessionID, presetID string) (map[string]interface{}, error)
	SetSessionSubprocessContext func(sessionID string, spec agentproc.ContextSpec, clear bool) (map[string]interface{}, error)
	// ProcessContextReserve for ValidateModelCatalog when context_reserve=0.
	ProcessContextReserve int

	// Image model support (kind=image catalog rows). Nil callbacks → generate_image
	// returns "image models not configured".
	ImageModelDefault func() (map[string]interface{}, error)          // first enabled kind=image row
	ImageModelGet     func(id string) (map[string]interface{}, error) // catalog row by id
	ImageClientFor    func(id string) (*model.Client, string, error)  // client, provider model id, err
	ImageTimeout      time.Duration

	// StageChatAttachment stores bytes and returns id,mime,kind (ADR-0019).
	// metaJSON is optional provenance (ADR-0029); empty for path/screenshot attaches.
	StageChatAttachment func(sessionID, name string, data []byte, metaJSON string) (id, mime, kind string, err error)

	// Desktop peers (ADR-0020)
	PeerHub              *peerhub.Hub
	ListComputers        func() ([]map[string]interface{}, error)
	GetSessionComputerID func(sessionID string) (string, error)
	SetSessionComputerID func(sessionID, computerID string) error
	// SetLastPeerAction persists a short last-action blurb on the session (session info UI).
	SetLastPeerAction func(sessionID, summary string)
	// PublicBaseURL returns the harness origin for Tailscale-reachable confirm links (no trailing slash).
	PublicBaseURL func() string
	// ListPendingConfirms returns open computer_confirm cards (for soft gates / UI).
	ListPendingConfirms func(sessionID string) []map[string]interface{}
	// Confirms is the harness-owned pending-confirm map (browser_handoff; PeerHub may be nil).
	Confirms *ConfirmStore
	// GetSessionBrowserProfile / SetSessionBrowserProfile persist the per-session profile override.
	GetSessionBrowserProfile func(sessionID string) (string, error)
	SetSessionBrowserProfile func(sessionID, profile string) error
	// HandoffTimeout overrides the 10-minute browser_handoff clock (tests).
	HandoffTimeout time.Duration

	// Thrash is ADR-0022 anti-repeat / escalate / sleep-block policy (set from CLI).
	Thrash    ThrashPolicy
	ThrashSet bool // true once main (or tests) assigned Thrash, including intentional zeros

	// MemIndex is the memory_search index ($MEMORY/memory-index.db). Main
	// opens it at startup; nil opens it lazily on the first search.
	MemIndex *memsearch.Index
	// MemIndexMaxAge is how stale the index may be before a search runs an
	// incremental reindex (0 = memsearch.DefaultMaxAge). Applied on lazy open.
	MemIndexMaxAge time.Duration
	memIndexMu     sync.Mutex

	mu sync.Mutex

	// agentAwaitMu guards agentAwaited: background call_agent_process tasks whose
	// tool call is blocking until the child exits. OnFinish skips PostContinuation
	// for those ids because the result returns in the tool response.
	agentAwaitMu sync.Mutex
	agentAwaited map[string]struct{}
}

// MarkAgentAwaited records that a tool call is waiting on this background agent task.
func (r *Registry) MarkAgentAwaited(taskID string) {
	if r == nil || taskID == "" {
		return
	}
	r.agentAwaitMu.Lock()
	defer r.agentAwaitMu.Unlock()
	if r.agentAwaited == nil {
		r.agentAwaited = make(map[string]struct{})
	}
	r.agentAwaited[taskID] = struct{}{}
}

// ClearAgentAwaited drops the wait mark so a later OnFinish can post a callback.
func (r *Registry) ClearAgentAwaited(taskID string) {
	if r == nil || taskID == "" {
		return
	}
	r.agentAwaitMu.Lock()
	defer r.agentAwaitMu.Unlock()
	delete(r.agentAwaited, taskID)
}

// IsAgentAwaited reports whether a tool call is currently blocking on this task.
func (r *Registry) IsAgentAwaited(taskID string) bool {
	if r == nil || taskID == "" {
		return false
	}
	r.agentAwaitMu.Lock()
	defer r.agentAwaitMu.Unlock()
	_, ok := r.agentAwaited[taskID]
	return ok
}

// Specs returns OpenAI tool definitions for built-ins + MCP (ADR-0005/0006).
func (r *Registry) Specs() []model.ToolSpec {
	out := allSpecs()
	if r == nil || r.Browser == nil || !r.Browser.Enabled() {
		out = filterBrowserSpecs(out)
	}
	if r != nil && r.MCP != nil {
		out = append(out, r.MCP.Specs()...)
	}
	return out
}

func filterBrowserSpecs(in []model.ToolSpec) []model.ToolSpec {
	out := make([]model.ToolSpec, 0, len(in))
	for _, s := range in {
		if strings.HasPrefix(s.Function.Name, "browser_") || s.Function.Name == "payment_fill" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// Execute runs a named tool. tc may be nil for simple tools (reads still work).
// Secret values from Settings → Secrets are masked in the result, which is what the
// transcript and the model see.
func (r *Registry) Execute(name, argsJSON string, tc *TurnContext) string {
	return r.ExecuteObserved(name, argsJSON, tc).Text
}

// ExecuteObserved runs a named tool and returns the model-facing text, any
// structured summary, and the tool error. Text is secret-scrubbed, same as Execute.
// Summary is nil when the tool does not report one. Err is nil when the tool succeeded.
func (r *Registry) ExecuteObserved(name, argsJSON string, tc *TurnContext) ObservedTool {
	obs := r.executeObserved(name, argsJSON, tc)
	obs.Text = config.ScrubSecrets(obs.Text)
	obs.Text = browser.ScrubResult(obs.Text)
	obs.Text = redactPasswordArgFromText(argsJSON, obs.Text)
	if obs.Err != nil {
		obs.Err = fmt.Errorf("%s", redactPasswordArgFromText(argsJSON, obs.Err.Error()))
	}
	return obs
}

// RedactPasswordArgs replaces a password field in tool-args JSON with
// [redacted:password] so transcripts and tool_log never keep the secret.
func RedactPasswordArgs(argsJSON string) string {
	argsJSON = strings.TrimSpace(argsJSON)
	if argsJSON == "" {
		return argsJSON
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(argsJSON), &m); err != nil {
		return argsJSON
	}
	changed := false
	if _, ok := m["password"]; ok {
		m["password"] = "[redacted:password]"
		changed = true
	}
	for _, k := range []string{"pan", "cvv", "card_number", "cvc"} {
		if _, ok := m[k]; ok {
			m[k] = "[redacted:payment]"
			changed = true
		}
	}
	if !changed {
		return argsJSON
	}
	b, err := json.Marshal(m)
	if err != nil {
		return argsJSON
	}
	return string(b)
}

func redactPasswordArgFromText(argsJSON, text string) string {
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(argsJSON), &m); err != nil {
		return text
	}
	if text == "" {
		return text
	}
	if pw, _ := m["password"].(string); pw != "" {
		text = strings.ReplaceAll(text, pw, "[redacted:password]")
	}
	for _, k := range []string{"pan", "cvv", "card_number", "cvc"} {
		if sec, _ := m[k].(string); sec != "" {
			text = strings.ReplaceAll(text, sec, "[redacted:payment]")
		}
	}
	return text
}

func (r *Registry) executeObserved(name, argsJSON string, tc *TurnContext) ObservedTool {
	if tc == nil {
		tc = &TurnContext{ReadPaths: map[string]bool{}}
	}
	if tc.ReadPaths == nil {
		tc.ReadPaths = map[string]bool{}
	}

	// ADR-0022: anti-repeat, escalate lock, sleep-only shell, eval-mutate, budgets.
	if err := r.preflightThrash(name, argsJSON, tc); err != nil {
		msg := "error: " + err.Error()
		r.postflightThrash(name, argsJSON, msg, tc)
		return ObservedTool{Text: r.noteRepeat(name, argsJSON, msg, tc), Err: err}
	}

	parent := context.Background()
	if tc.Ctx != nil {
		parent = tc.Ctx
	}

	// MCP tools (namespaced mcp_*)
	if r.MCP != nil && r.MCP.IsMCPTool(name) {
		// timeout enforced inside MCP sessions; outer bound 2m; honor turn cancel
		ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
		defer cancel()
		out := r.clampResult(name, r.MCP.Execute(ctx, name, argsJSON))
		r.postflightThrash(name, argsJSON, out, tc)
		return ObservedTool{Text: r.noteRepeat(name, argsJSON, out, tc)}
	}

	var out string
	var summary *ResultSummary
	var err error
	switch name {
	case "file_read":
		out, err = r.fileRead(argsJSON, tc)
	case "file_write":
		out, err = r.fileWrite(argsJSON)
	case "list_files":
		out, err = r.listFiles(argsJSON)
	case "codebase_summary":
		out, err = r.codebaseSummary(argsJSON)
	case "grep":
		out, err = r.grep(argsJSON)
	case "glob":
		out, err = r.glob(argsJSON)
	case "edit_file":
		out, err = r.editFile(argsJSON, tc)
	case "apply_patch":
		out, err = r.applyPatch(argsJSON, tc)
	case "shell_execute":
		out, summary, err = r.shellExecute(argsJSON, tc)
	case "ssh_exec":
		out, summary, err = r.sshExec(argsJSON, tc)
	case "start_background_task":
		out, err = r.startBG(argsJSON, tc)
	case "kill_background_task":
		out, err = r.killBG(argsJSON)
	case "check_background_task":
		out, err = r.checkBG(argsJSON, tc)
	case "schedule_continuation":
		out, err = r.scheduleContinuation(argsJSON, tc)
	case "watch":
		out, err = r.watchTool(argsJSON, tc)
	case "cron_list":
		out, err = r.cronList(argsJSON)
	case "cron_get":
		out, err = r.cronGet(argsJSON)
	case "cron_create":
		out, err = r.cronCreate(argsJSON)
	case "cron_update":
		out, err = r.cronUpdate(argsJSON)
	case "cron_delete":
		out, err = r.cronDelete(argsJSON)
	case "cron_run":
		out, err = r.cronRun(argsJSON)
	case "manage_sinks":
		out, err = r.manageSinks(argsJSON, tc)
	case "model_list":
		out, err = r.modelList(argsJSON)
	case "model_get":
		out, err = r.modelGet(argsJSON)
	case "model_add":
		out, err = r.modelAdd(argsJSON)
	case "model_update":
		out, err = r.modelUpdate(argsJSON)
	case "model_fallback_chain":
		out, err = r.modelFallbackChain(argsJSON, tc)
	case "session_set_model":
		out, err = r.sessionSetModel(argsJSON, tc)
	case "agent_preset_list":
		out, err = r.agentPresetList(argsJSON)
	case "agent_preset_get":
		out, err = r.agentPresetGet(argsJSON)
	case "session_set_agent_preset":
		out, err = r.sessionSetAgentPreset(argsJSON, tc)
	case "session_set_subprocess_context":
		out, err = r.sessionSetSubprocessContext(argsJSON, tc)
	case "get_context_usage":
		out, err = r.getContextUsage(tc)
	case "session_compact":
		out, err = r.sessionCompact(argsJSON, tc)
	case "memory_search":
		out, summary, err = r.memorySearch(argsJSON)
	case "memory_fetch":
		out, err = r.memoryFetch(argsJSON)
	case "memory_write":
		out, err = r.memoryWrite(argsJSON)
	case "skill_search":
		out, err = r.skillSearch(argsJSON)
	case "skill_load":
		out, err = r.skillLoad(argsJSON)
	case "attach_file":
		out, err = r.attachFile(argsJSON, tc)
	case "message_attach":
		out, err = r.messageAttach(argsJSON, tc)
	case "view_image":
		out, err = r.viewImage(argsJSON, tc)
	case "attach_from_url":
		out, err = r.attachFromURL(argsJSON, tc)
	case "generate_image":
		out, err = r.generateImage(argsJSON, tc)
	case "web_fetch":
		out, err = r.webFetch(argsJSON, tc)
	case "call_agent_process":
		out, err = r.callAgentProcess(argsJSON, tc)
	case "mpub_publish":
		out, err = r.mpubPublish(argsJSON, tc)
	case "mpub_list":
		out, err = r.mpubList(argsJSON)
	case "mpub_get":
		out, err = r.mpubGet(argsJSON)
	case "mpub_unpublish":
		out, err = r.mpubUnpublish(argsJSON)
	case "mpub_set_visibility":
		out, err = r.mpubSetVisibility(argsJSON)
	case "computer_list":
		out, err = r.computerList(argsJSON)
	case "computer_bind":
		out, err = r.computerBind(argsJSON, tc)
	case "computer_screenshot":
		out, err = r.computerScreenshot(argsJSON, tc)
	case "computer_desktop_act":
		out, err = r.computerDesktopAct(argsJSON, tc)
	case "computer_ax":
		out, err = r.computerAX(argsJSON, tc)
	case "computer_exec":
		out, err = r.computerExec(argsJSON, tc)
	case "computer_browser_ensure":
		out, err = r.computerBrowserEnsure(argsJSON, tc)
	case "computer_browser_tabs":
		out, err = r.computerBrowser(argsJSON, tc, "browser_tabs")
	case "computer_browser_open":
		out, err = r.computerBrowser(argsJSON, tc, "browser_open")
	case "computer_browser_snapshot":
		out, err = r.computerBrowser(argsJSON, tc, "browser_snapshot")
	case "computer_browser_act":
		out, err = r.computerBrowser(argsJSON, tc, "browser_act")
	case "browser_ensure":
		out, err = r.browserEnsure(argsJSON, tc)
	case "browser_tabs":
		out, err = r.browserTabs(argsJSON, tc)
	case "browser_open":
		out, err = r.browserOpen(argsJSON, tc)
	case "browser_snapshot":
		out, err = r.browserSnapshot(argsJSON, tc)
	case "browser_act":
		out, err = r.browserAct(argsJSON, tc)
	case "browser_profile":
		out, err = r.browserProfile(argsJSON, tc)
	case "browser_handoff":
		out, err = r.browserHandoff(argsJSON, tc)
	case "browser_credentials":
		out, err = r.browserCredentials(argsJSON, tc)
	case "payment_profiles":
		out, err = r.paymentProfiles(argsJSON, tc)
	case "payment_fill":
		out, err = r.paymentFill(argsJSON, tc)
	case "computer_confirm":
		out, err = r.computerConfirm(argsJSON, tc)
	case "computer_stop":
		out, err = r.computerStop(argsJSON, tc)
	default:
		err = fmt.Errorf("unknown tool %q", name)
		msg := "error: " + err.Error()
		r.postflightThrash(name, argsJSON, msg, tc)
		return ObservedTool{Text: msg, Err: err}
	}
	if err != nil {
		msg := "error: " + err.Error()
		r.postflightThrash(name, argsJSON, msg, tc)
		return ObservedTool{Text: r.noteRepeat(name, argsJSON, msg, tc), Summary: summary, Err: err}
	}
	// Eval mutate soft warning (under hard limit)
	if name == "computer_browser_act" || name == "browser_act" {
		r.ensureThrashPolicy()
		if w := EvalMutateWarning(argsJSON, tc.Thrash, r.Thrash.EvalMutateMax); w != "" {
			out = out + w
		}
	}
	// ADR-0040 D1: overflow spills to .tool-results/ with a resume marker.
	result := r.clampResult(name, out)
	r.postflightThrash(name, argsJSON, result, tc)
	// Advisory when escalate lock just engaged
	if tc.Thrash != nil && tc.Thrash.EscalateLock && tc.OnHarnessNote != nil {
		// only note occasionally — caller may ignore duplicates
		tc.OnHarnessNote("[harness] escalate lock: computer click blocked until confirm / different approach (ADR-0022)")
	}
	return ObservedTool{Text: r.noteRepeat(name, argsJSON, result, tc), Summary: summary}
}

// resolve maps a path into the workspace jail.
// Relative paths are joined to the workspace root.
// Absolute paths are allowed when they resolve under the workspace
// (agents often pass abs paths from list_files / prior tool output).
func (r *Registry) resolve(rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("path is required")
	}
	absWS, err := filepath.Abs(r.Workspace)
	if err != nil {
		return "", err
	}
	var absFull string
	if filepath.IsAbs(rel) {
		absFull, err = filepath.Abs(filepath.Clean(rel))
		if err != nil {
			return "", err
		}
	} else {
		clean := filepath.Clean(rel)
		if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("path escapes workspace")
		}
		absFull, err = filepath.Abs(filepath.Join(r.Workspace, clean))
		if err != nil {
			return "", err
		}
	}
	if absFull != absWS && !strings.HasPrefix(absFull, absWS+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes workspace")
	}
	return absFull, nil
}

func (r *Registry) resolveMemory(rel string) (string, error) {
	if r.Memory == "" {
		return "", fmt.Errorf("memory root not configured")
	}
	if rel == "" {
		return "", fmt.Errorf("path is required")
	}
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) {
		abs, err := filepath.Abs(clean)
		if err != nil {
			return "", err
		}
		if abs != r.Memory && !strings.HasPrefix(abs, r.Memory+string(os.PathSeparator)) {
			return "", fmt.Errorf("path escapes memory root")
		}
		return abs, nil
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes memory root")
	}
	full := filepath.Join(r.Memory, clean)
	abs, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if abs != r.Memory && !strings.HasPrefix(abs, r.Memory+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes memory root")
	}
	return abs, nil
}

func mustJSON(v interface{}) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func parseArgs(argsJSON string, dest interface{}) error {
	if argsJSON == "" || argsJSON == "null" {
		return nil
	}
	return json.Unmarshal([]byte(argsJSON), dest)
}
