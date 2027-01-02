package agentproc

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/memory"
)

// Status of a background agent process.
type Status string

const (
	StatusRunning Status = "running"
	StatusExited  Status = "exited"
	StatusKilled  Status = "killed"
	StatusFailed  Status = "failed"
)

// Task tracks one external agent invocation.
type Task struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Format    string `json:"format"`
	Prompt    string `json:"prompt"`
	// ContextMarker is a short "full+memory · 14k chars" label (ADR-0031); Prompt is the user task only.
	ContextMarker string     `json:"context_marker,omitempty"`
	CWD           string     `json:"cwd"`
	Status        Status     `json:"status"`
	PID           int        `json:"pid,omitempty"`
	ExitCode      *int       `json:"exit_code,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
	Result        *Result    `json:"result,omitempty"`
	Error         string     `json:"error,omitempty"`
	Command       []string   `json:"command,omitempty"`
	// AgentSessionID is the session id pinned on or reported by the child CLI (ADR-0035), if its driver supports it.
	AgentSessionID string `json:"agent_session_id,omitempty"`
	// EnvMode records which env policy the child ran under (subscription | inherit), so a
	// poll can show whether API keys were in play.
	EnvMode string `json:"env_mode,omitempty"`
	// Progress is filled on Get/List while running (or at finish).
	Progress *Progress `json:"progress,omitempty"`

	live       *liveTracker  // multi-signal liveness (background tasks only)
	done       chan struct{} // closed by finishTask
	cmd        *exec.Cmd
	cancel     context.CancelFunc
	stdoutSnap *limitedBuf // live capture for write-signal heuristics
	stderrSnap *limitedBuf
}

// Manager runs and tracks call_agent_process invocations (ADR-0014).
type Manager struct {
	mu      sync.Mutex
	cfg     Config
	tasks   map[string]*Task
	bySess  map[string]map[string]struct{}
	active  map[string]int // sessionID → running count (sync + bg)
	wsRoot  string
	memRoot string
	// Notify (optional) is called with the session id after a background task
	// starts or finishes, outside the lock (live UI chips). Set before first use.
	Notify func(sessionID string)
	// OnFinish (optional) is called after a background task reaches a terminal
	// status, outside the lock. Set before first use.
	OnFinish func(sessionID, taskID string)
}

// New loads config from memory root and binds workspace jail.
func New(memoryRoot, workspace string) (*Manager, error) {
	cfg, err := Load(ConfigPath(memoryRoot))
	if err != nil {
		return nil, err
	}
	absWS, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	absMem, _ := filepath.Abs(memoryRoot)
	return &Manager{
		cfg:     cfg,
		tasks:   make(map[string]*Task),
		bySess:  make(map[string]map[string]struct{}),
		active:  make(map[string]int),
		wsRoot:  absWS,
		memRoot: absMem,
	}, nil
}

// Config returns loaded config.
func (m *Manager) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

// SetContext updates the live global context default and persists agent_process.json (ADR-0031).
func (m *Manager) SetContext(c ContextConfig) error {
	if m == nil {
		return fmt.Errorf("agents unavailable")
	}
	if c.MaxChars <= 0 {
		c.MaxChars = DefaultContextMaxChars
	}
	if c.Default == nil {
		c.Default = []string{}
	}
	m.mu.Lock()
	m.cfg.Context = c
	cfg := m.cfg
	path := ConfigPath(m.memRoot)
	m.mu.Unlock()
	return Save(path, cfg)
}

// SetLimits updates the live subprocess timeout window and persists agent_process.json.
// clampTimeout reads m.cfg under mu on each launch, so the new cap applies to later
// RunSync and StartBackground calls. A launch already inside context.WithTimeout keeps
// the deadline it started with.
func (m *Manager) SetLimits(l Limits) error {
	if m == nil {
		return fmt.Errorf("agents unavailable")
	}
	if err := ValidateLimits(l); err != nil {
		return err
	}
	m.mu.Lock()
	m.cfg.DefaultTimeoutSec = l.DefaultTimeoutSec
	m.cfg.MaxTimeoutSec = l.MaxTimeoutSec
	cfg := m.cfg
	path := ConfigPath(m.memRoot)
	m.mu.Unlock()
	return Save(path, cfg)
}

// SystemAgentsEnabled reports whether system sessions may call agents.
func (m *Manager) SystemAgentsEnabled() bool {
	return m.Config().SystemAgentsEnabled
}

// ResolveCWD resolves cwd/workdir under workspace; creates workdir if set.
func (m *Manager) ResolveCWD(cwdRel, workdir string) (string, error) {
	base := m.wsRoot
	if cwdRel != "" && cwdRel != "." {
		p, err := jailJoin(m.wsRoot, cwdRel)
		if err != nil {
			return "", err
		}
		base = p
	}
	if workdir != "" {
		p, err := jailJoin(base, workdir)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			return "", fmt.Errorf("workdir: %w", err)
		}
		return p, nil
	}
	st, err := os.Stat(base)
	if err != nil {
		return "", fmt.Errorf("cwd: %w", err)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("cwd is not a directory")
	}
	return base, nil
}

// RunSync executes the agent and waits (honors ctx cancel / turn Stop).
func (m *Manager) RunSync(ctx context.Context, sessionID string, req Request) (Result, error) {
	req = applyContextInject(req)
	req.AgentSessionID = uuid.NewString()
	argv, cwd, dcfg, err := m.prepare(req)
	if err != nil {
		return Result{}, err
	}
	if err := m.acquire(sessionID); err != nil {
		return Result{}, err
	}
	defer m.release(sessionID)

	timeout := m.clampTimeout(req.TimeoutSec)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	// Same as tools.shellExecute: kill process group on cancel so Wait cannot
	// hang on stdout/stderr held open by descendants.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = mergeEnv(dcfg.Env, m.resolveEnvMode(req.EnvMode))

	var stdout, stderr bytes.Buffer
	maxOut := m.maxOut()
	cmd.Stdout = &limitedBuf{buf: &stdout, max: maxOut}
	cmd.Stderr = &limitedBuf{buf: &stderr, max: maxOut}

	if err = cmd.Start(); err != nil {
		return Result{}, err
	}
	waitDone := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			killProcessGroup(cmd)
		case <-waitDone:
		}
	}()
	err = cmd.Wait()
	close(waitDone)

	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
			err = nil
		} else {
			killProcessGroup(cmd)
			drv, _ := driverFor(req.Format)
			res := drv.Parse(stdout.String(), stderr.String(), -1)
			res.DurationMs = time.Since(start).Milliseconds()
			res.CWD = cwd
			res.Command = argv
			res.Format = req.Format
			res.OK = false
			if runCtx.Err() != nil {
				res.Error = runCtx.Err().Error()
			} else {
				res.Error = err.Error()
			}
			return res, nil
		}
	}
	if runCtx.Err() != nil {
		killProcessGroup(cmd)
	}

	drv, _ := driverFor(req.Format)
	res := drv.Parse(stdout.String(), stderr.String(), code)
	res.DurationMs = time.Since(start).Milliseconds()
	res.CWD = cwd
	res.Command = argv
	res.Format = req.Format
	return res, nil
}

// StartBackground launches without waiting; returns task id for polling.
func (m *Manager) StartBackground(sessionID string, req Request) (*Task, error) {
	userPrompt := req.Prompt
	marker := req.ContextMarker
	req = applyContextInject(req)
	req.AgentSessionID = uuid.NewString()
	argv, cwd, dcfg, err := m.prepare(req)
	if err != nil {
		return nil, err
	}
	if err := m.acquire(sessionID); err != nil {
		return nil, err
	}

	timeout := m.clampTimeout(req.TimeoutSec)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = mergeEnv(dcfg.Env, m.resolveEnvMode(req.EnvMode))

	var stdout, stderr bytes.Buffer
	maxOut := m.maxOut()
	outW := &limitedBuf{buf: &stdout, max: maxOut}
	errW := &limitedBuf{buf: &stderr, max: maxOut}
	cmd.Stdout = outW
	cmd.Stderr = errW

	agentSID := ""
	if dcfg.SessionPinned() {
		agentSID = req.AgentSessionID
	}
	startedAt := time.Now()
	live := newLiveTracker(req.Format, agentSID, startedAt, dcfg, m.Config(), cmd.Env,
		func() int64 { return outW.seen.Load() + errW.seen.Load() })

	id := memory.NewSessionID()
	t := &Task{
		ID:             id,
		SessionID:      sessionID,
		Format:         req.Format,
		Prompt:         userPrompt,
		ContextMarker:  marker,
		CWD:            cwd,
		Status:         StatusRunning,
		StartedAt:      startedAt,
		Command:        argv,
		AgentSessionID: agentSID,
		EnvMode:        m.resolveEnvMode(req.EnvMode),
		live:           live,
		done:           make(chan struct{}),
		cmd:            cmd,
		cancel:         cancel,
		stdoutSnap:     outW,
		stderrSnap:     errW,
	}

	m.mu.Lock()
	m.tasks[id] = t
	if m.bySess[sessionID] == nil {
		m.bySess[sessionID] = make(map[string]struct{})
	}
	m.bySess[sessionID][id] = struct{}{}
	m.mu.Unlock()

	if req.OnRegistered != nil {
		req.OnRegistered(id)
	}

	if err := cmd.Start(); err != nil {
		m.finishTask(t, StatusFailed, nil, nil, err.Error())
		m.release(sessionID)
		return t, err
	}
	t.PID = cmd.Process.Pid
	live.setPID(t.PID)
	exited := make(chan struct{})
	go sampleLiveness(live, m.Config().Liveness.withDefaults().SampleSec, exited)
	m.notify(sessionID)

	go func() {
		defer close(exited)
		waitDone := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				killProcessGroup(cmd)
			case <-waitDone:
			}
		}()
		waitErr := cmd.Wait()
		close(waitDone)
		code := 0
		st := StatusExited
		if waitErr != nil {
			if ee, ok := waitErr.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				m.finishTask(t, StatusFailed, nil, nil, waitErr.Error())
				m.release(sessionID)
				return
			}
		}
		select {
		case <-ctx.Done():
			st = StatusKilled
		default:
		}
		drv, _ := driverFor(req.Format)
		res := drv.Parse(stdout.String(), stderr.String(), code)
		res.DurationMs = time.Since(t.StartedAt).Milliseconds()
		res.CWD = cwd
		res.Command = argv
		res.Format = req.Format
		m.finishTask(t, st, &code, &res, "")
		m.release(sessionID)
	}()

	return t, nil
}

// sampleLiveness ticks the tracker's process/output signals until the child exits,
// so the verdict does not depend on poll cadence (ADR-0035).
func sampleLiveness(lt *liveTracker, everySec int, exited <-chan struct{}) {
	if everySec <= 0 {
		everySec = 5
	}
	tk := time.NewTicker(time.Duration(everySec) * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-exited:
			return
		case now := <-tk.C:
			lt.tick(now)
		}
	}
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	time.Sleep(150 * time.Millisecond)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// Get returns a task snapshot (with progress / stuck_hint for running tasks).
func (m *Manager) Get(id string) (*Task, bool) {
	m.mu.Lock()
	t, ok := m.tasks[id]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	m.refreshProgress(t)
	// Optional auto-kill when stuck
	if t.Status == StatusRunning && t.Progress != nil && t.Progress.StuckHint && m.Config().StuckKill {
		_ = m.Kill(id, true)
		m.mu.Lock()
		if t.Status == StatusRunning {
			// Kill is async; mark advisory error if still running
			t.Error = "stuck_kill: " + t.Progress.StuckReason
		}
		m.mu.Unlock()
		m.refreshProgress(t)
	}
	return m.snapshotTask(t), true
}

// Status is a cheap lookup (no progress refresh) for callers that poll often.
func (m *Manager) Status(id string) (Status, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return "", false
	}
	return t.Status, true
}

// List session agent tasks.
func (m *Manager) List(sessionID string) []*Task {
	m.mu.Lock()
	ids := make([]string, 0, len(m.bySess[sessionID]))
	for id := range m.bySess[sessionID] {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	var out []*Task
	for _, id := range ids {
		if t, ok := m.Get(id); ok {
			out = append(out, t)
		}
	}
	return out
}

func (m *Manager) snapshotTask(t *Task) *Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *t
	if t.Result != nil {
		r := *t.Result
		cp.Result = &r
	}
	if t.Progress != nil {
		p := *t.Progress
		cp.Progress = &p
	}
	// Don't expose buffer pointers
	cp.stdoutSnap = nil
	cp.stderrSnap = nil
	cp.cmd = nil
	cp.cancel = nil
	cp.live = nil
	cp.done = nil
	return &cp
}

func (m *Manager) refreshProgress(t *Task) {
	if t == nil {
		return
	}
	stuckAfter := m.Config().StuckAfter()
	var outS, errS string
	m.mu.Lock()
	if t.stdoutSnap != nil {
		outS = t.stdoutSnap.String()
	}
	if t.stderrSnap != nil {
		errS = t.stderrSnap.String()
	}
	if t.live != nil && t.cmd != nil && t.AgentSessionID == "" && strings.EqualFold(strings.TrimSpace(t.Format), "codex") {
		if id := codexThreadID(outS); id != "" {
			t.AgentSessionID = id
			t.live.mu.Lock()
			t.live.sessionID = id
			t.live.globs = expandStateGlobs(m.cfg.Drivers["codex"].StateGlobs, id, envLookup(t.cmd.Env))
			t.live.mu.Unlock()
		}
	}
	snapshot := *t
	m.mu.Unlock()
	// mtime walk outside lock
	prog := buildProgress(&snapshot, stuckAfter, outS, errS)
	m.mu.Lock()
	t.Progress = &prog
	m.mu.Unlock()
}

// Kill terminates a background agent task.
func (m *Manager) Kill(taskID string, force bool) error {
	m.mu.Lock()
	t, ok := m.tasks[taskID]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("agent task not found")
	}
	if t.Status != StatusRunning || t.cmd == nil || t.cmd.Process == nil {
		return fmt.Errorf("agent task not running")
	}
	if t.cancel != nil {
		t.cancel()
	}
	pgid := t.cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	if force {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	} else {
		go func() {
			time.Sleep(5 * time.Second)
			m.mu.Lock()
			still := t.Status == StatusRunning
			m.mu.Unlock()
			if still {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}()
	}
	return nil
}

// KillSession kills all running agent tasks for a session.
func (m *Manager) KillSession(sessionID string) {
	for _, t := range m.List(sessionID) {
		if t.Status == StatusRunning {
			_ = m.Kill(t.ID, true)
		}
	}
}

// KillAllRunning signals every running agent process group (non-blocking).
// SIGTERM then async SIGKILL escalate — does not wait for children to exit.
// Used on harness shutdown so call_agent_process children are not left orphaned.
func (m *Manager) KillAllRunning() int {
	m.mu.Lock()
	var running []*Task
	for _, t := range m.tasks {
		if t.Status == StatusRunning && t.cmd != nil && t.cmd.Process != nil {
			running = append(running, t)
		}
	}
	m.mu.Unlock()
	for _, t := range running {
		if t.cancel != nil {
			t.cancel()
		}
		pgid := t.cmd.Process.Pid
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		go func(pid int, task *Task) {
			time.Sleep(2 * time.Second)
			m.mu.Lock()
			still := task.Status == StatusRunning
			m.mu.Unlock()
			if still {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}(pgid, t)
	}
	return len(running)
}

func (m *Manager) prepare(req Request) (argv []string, cwd string, dcfg DriverConfig, err error) {
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		return nil, "", dcfg, fmt.Errorf("format is required (grok|claude|opencode|codex)")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, "", dcfg, fmt.Errorf("prompt is required")
	}
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()

	dcfg, ok := cfg.Drivers[format]
	if !ok {
		def := DefaultConfig()
		dcfg, ok = def.Drivers[format]
		if !ok {
			return nil, "", dcfg, fmt.Errorf("driver %q not configured", format)
		}
	}
	if !dcfg.Enabled && !req.IgnoreDriverEnabled {
		return nil, "", dcfg, fmt.Errorf("driver %q is disabled in agent_process.json", format)
	}
	if c := strings.TrimSpace(req.CommandOverride); c != "" {
		dcfg.Command = c
	}
	if req.ArgsOverride != nil {
		dcfg.DefaultArgs = req.ArgsOverride
	}

	drv, err := driverFor(format)
	if err != nil {
		return nil, "", dcfg, err
	}
	if req.OutputFormat == "" {
		req.OutputFormat = "json"
		if dcfg.DefaultOutputFormat != "" {
			req.OutputFormat = dcfg.DefaultOutputFormat
		} else if !drv.SupportsJSON() {
			req.OutputFormat = "plain"
		}
	}
	cwd = req.CWD
	if cwd == "" {
		cwd = m.wsRoot
	}
	req.CWD = cwd
	argv, err = drv.BuildArgv(req, dcfg)
	if err != nil {
		return nil, "", dcfg, err
	}
	return argv, cwd, dcfg, nil
}

// ClampTimeout is the wall timeout StartBackground and RunSync apply for timeout_sec.
func (m *Manager) ClampTimeout(sec int) time.Duration {
	return m.clampTimeout(sec)
}

func (m *Manager) clampTimeout(sec int) time.Duration {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	timeout := cfg.DefaultTimeout()
	if sec > 0 {
		timeout = time.Duration(sec) * time.Second
	}
	if max := cfg.MaxTimeout(); timeout > max {
		timeout = max
	}
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	return timeout
}

func (m *Manager) maxOut() int {
	m.mu.Lock()
	n := m.cfg.MaxOutputBytes
	m.mu.Unlock()
	if n <= 0 {
		return 1 << 20
	}
	return n
}

func (m *Manager) acquire(sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	max := m.cfg.MaxPerSession
	if max <= 0 {
		max = 10
	}
	if m.active[sessionID] >= max {
		return fmt.Errorf("max concurrent agent processes (%d) for session", max)
	}
	m.active[sessionID]++
	return nil
}

func (m *Manager) release(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active[sessionID] > 0 {
		m.active[sessionID]--
	}
}

func (m *Manager) finishTask(t *Task, st Status, code *int, res *Result, errMsg string) {
	m.mu.Lock()
	if t.Status != StatusRunning {
		m.mu.Unlock()
		return
	}
	t.Status = st
	t.ExitCode = code
	t.Result = res
	t.Error = errMsg
	now := time.Now()
	t.EndedAt = &now
	t.cancel = nil
	done := t.done
	sessionID, taskID := t.SessionID, t.ID
	m.mu.Unlock()
	m.notify(sessionID)
	// OnFinish before close(done): a waiter blocked on Done must still see the
	// awaited flag so the harness can skip the completion continuation.
	if m.OnFinish != nil && sessionID != "" && taskID != "" {
		m.OnFinish(sessionID, taskID)
	}
	if done != nil {
		close(done)
	}
}

func (m *Manager) notify(sessionID string) {
	if m != nil && m.Notify != nil && sessionID != "" {
		m.Notify(sessionID)
	}
}

// Done returns a channel closed when the background task finishes, so a waiter
// can block instead of polling Get. Nil (blocks forever) for an unknown id.
func (m *Manager) Done(id string) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tasks[id]; ok {
		return t.done
	}
	return nil
}

// mergeEnv is the child env for coding-agent CLIs: harness env + live Settings → Secrets,
// filtered by the env policy. subscription (the default) withholds every credential-shaped
// name (config.IsAgentCredentialVar) so claude/grok/opencode/codex use the operator's own
// logged-in subscription instead of metered API keys; inherit passes the full env so a
// child can bill an API key deliberately. Driver extras always apply verbatim.
func mergeEnv(extra map[string]string, mode string) []string {
	if mode == EnvModeInherit {
		return config.ChildEnv(extra)
	}
	return config.ChildEnvForAgent(extra)
}

// resolveEnvMode applies a per-call override, else the configured default. An unparseable
// override falls back to the default rather than to inheritance (fail safe).
func (m *Manager) resolveEnvMode(mode string) string {
	if strings.TrimSpace(mode) == "" {
		return m.Config().AgentEnvMode()
	}
	if out, err := NormalizeEnvMode(mode); err == nil {
		return out
	}
	return m.Config().AgentEnvMode()
}

// JoinUnderWorkspace resolves rel under root. Empty or "." returns root.
// An absolute rel is kept only when it stays inside root.
func JoinUnderWorkspace(root, rel string) (string, error) {
	return jailJoin(root, rel)
}

func jailJoin(root, rel string) (string, error) {
	if rel == "" || rel == "." {
		return root, nil
	}
	var abs string
	if filepath.IsAbs(rel) {
		var err error
		abs, err = filepath.Abs(rel)
		if err != nil {
			return "", err
		}
	} else {
		abs = filepath.Clean(filepath.Join(root, rel))
	}
	relTo, err := filepath.Rel(root, abs)
	if err != nil || relTo == ".." || strings.HasPrefix(relTo, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes workspace")
	}
	return abs, nil
}

type limitedBuf struct {
	mu   sync.Mutex
	buf  *bytes.Buffer
	max  int
	n    int
	seen atomic.Int64 // total bytes offered, including past max (output liveness signal)
}

func (w *limitedBuf) Write(p []byte) (int, error) {
	w.seen.Add(int64(len(p)))
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.n >= w.max {
		return len(p), nil
	}
	remain := w.max - w.n
	if len(p) > remain {
		_, _ = w.buf.Write(p[:remain])
		w.n = w.max
		return len(p), nil
	}
	n, err := w.buf.Write(p)
	w.n += n
	return n, err
}

func (w *limitedBuf) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}
