package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rendicott/marble/internal/agentproc"
)

type agentProcArgs struct {
	Format          string      `json:"format"`
	Prompt          string      `json:"prompt"`
	CWD             string      `json:"cwd"`
	Workdir         string      `json:"workdir"`
	OutputFormat    string      `json:"output_format"`
	TimeoutSec      int         `json:"timeout_sec"`
	Model           string      `json:"model"`
	ExtraArgs       []string    `json:"extra_args"`
	Background      bool        `json:"background"`
	Wait            *bool       `json:"wait"`             // unset with background=true means wait (default true)
	WaitTimeoutSec  int         `json:"wait_timeout_sec"` // optional cap on how long the tool blocks
	TaskID          string      `json:"task_id"`          // poll existing bg agent task
	Detail          bool        `json:"detail"`           // include full command/prompt on poll
	Kill            bool        `json:"kill"`
	Context         interface{} `json:"context"`
	ContextMaxChars int         `json:"context_max_chars"`
	// EnvMode is the child env policy: "subscription" (default) withholds API-key and
	// base-URL vars so the CLI uses its own login; "inherit" passes the full harness env.
	EnvMode string `json:"env_mode"`
}

func (r *Registry) callAgentProcess(argsJSON string, tc *TurnContext) (string, error) {
	if r.Agents == nil {
		return "", fmt.Errorf("call_agent_process not configured")
	}
	var a agentProcArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	// Validate env_mode up front: a typo must fail loud rather than silently pick
	// subscription or, worse, inherit.
	envMode, err := agentproc.NormalizeEnvMode(a.EnvMode)
	if err != nil {
		return "", err
	}

	// Poll / kill existing background agent task
	if a.TaskID != "" {
		if a.Kill {
			if err := r.Agents.Kill(a.TaskID, true); err != nil {
				return "", err
			}
			t, ok := r.Agents.Get(a.TaskID)
			if !ok {
				return mustJSON(map[string]interface{}{
					"agent_task_id": a.TaskID,
					"status":        "killed",
					"note":          "kill requested",
				}), nil
			}
			return mustJSON(taskView(t, true)), nil
		}
		t, ok := r.Agents.Get(a.TaskID)
		if !ok {
			return "", fmt.Errorf("agent task not found")
		}
		return mustJSON(taskView(t, a.Detail)), nil
	}

	if tc != nil && tc.SessionKind == "system" && !r.Agents.SystemAgentsEnabled() {
		return "", fmt.Errorf("call_agent_process disabled for system agents (set system_agents_enabled in agent_process.json)")
	}
	sessionID := ""
	if tc != nil {
		sessionID = tc.SessionID
	}
	if sessionID == "" {
		return "", fmt.Errorf("session context required")
	}

	cwd, err := r.Agents.ResolveCWD(a.CWD, a.Workdir)
	if err != nil {
		return "", err
	}

	req := agentproc.Request{
		Format:       a.Format,
		Prompt:       a.Prompt,
		CWD:          cwd,
		OutputFormat: a.OutputFormat,
		TimeoutSec:   a.TimeoutSec,
		Model:        a.Model,
		ExtraArgs:    a.ExtraArgs,
		Background:   a.Background,
		EnvMode:      envMode,
	}
	if block, marker := r.assembleAgentContext(tc, a.Context, a.ContextMaxChars, a.Prompt); marker != "" || block != "" {
		req.ContextBlock = block
		req.ContextMarker = marker
	}

	if a.Background {
		wait := true
		if a.Wait != nil {
			wait = *a.Wait
		}
		if wait {
			req.OnRegistered = func(id string) { r.MarkAgentAwaited(id) }
		}
		t, err := r.Agents.StartBackground(sessionID, req)
		if err != nil {
			if t != nil {
				r.ClearAgentAwaited(t.ID)
			}
			return "", err
		}
		if wait {
			r.MarkAgentAwaited(t.ID)
			defer r.ClearAgentAwaited(t.ID)
			return r.waitAgentTask(t.ID, a, tc)
		}
		// Detached: return immediately. First response includes command once;
		// subsequent polls omit unless detail=true.
		return mustJSON(map[string]interface{}{
			"agent_task_id":  t.ID,
			"status":         t.Status,
			"format":         t.Format,
			"cwd":            t.CWD,
			"pid":            t.PID,
			"started_at":     t.StartedAt.Format(time.RFC3339),
			"command":        t.Command,
			"env_mode":       envMode,
			"prompt_preview": contextPreview(t),
			"poll": map[string]string{
				"task_id": t.ID,
			},
			"note": "Background agent started detached (wait:false). The harness posts a completion callback when it finishes — do not poll in a loop and do not call schedule_continuation for this task. " +
				"Optional progress check: {\"task_id\":\"" + t.ID + "\"}. " +
				"Judge progress by progress.alive / alive_age_sec / phase / signals, not by identical poll text or missing file writes " +
				"(long reasoning before the first edit is normal). Kill only if stuck_hint (every signal quiet for stuck_after_sec; see stuck_reason). " +
				"Kill: {\"task_id\":\"" + t.ID + "\",\"kill\":true}. Prefer shorter prompts + medium effort.",
		}), nil
	}

	parent := context.Background()
	if tc != nil && tc.Ctx != nil {
		parent = tc.Ctx
	}
	res, err := r.Agents.RunSync(parent, sessionID, req)
	// Always return JSON body; err is rare (setup)
	if err != nil && res.Summary == "" && res.Error == "" {
		return "", err
	}
	return mustJSON(res), nil
}

// waitAgentTask blocks until the background task finishes, the wait deadline, or the turn ctx.
// It does not kill the child on deadline or cancel.
func (r *Registry) waitAgentTask(taskID string, a agentProcArgs, tc *TurnContext) (string, error) {
	waitFor := r.Agents.ClampTimeout(a.TimeoutSec)
	if a.WaitTimeoutSec > 0 {
		waitFor = time.Duration(a.WaitTimeoutSec) * time.Second
	}
	timer := time.NewTimer(waitFor)
	defer timer.Stop()

	var turnDone <-chan struct{}
	if tc != nil && tc.Ctx != nil {
		turnDone = tc.Ctx.Done()
	}
	done := r.Agents.Done(taskID)

	select {
	case <-done:
		return r.finishedAgentWaitView(taskID)
	case <-timer.C:
		if finished, out, err := r.agentWaitIfDone(taskID); finished {
			return out, err
		}
		return r.runningAgentWaitView(taskID, "still running; the harness will post a callback when it finishes")
	case <-turnDone:
		if finished, out, err := r.agentWaitIfDone(taskID); finished {
			return out, err
		}
		return r.runningAgentWaitView(taskID, "turn interrupted; task keeps running; a callback will be posted on completion")
	}
}

func (r *Registry) agentWaitIfDone(taskID string) (bool, string, error) {
	st, ok := r.Agents.Status(taskID)
	if !ok || st == agentproc.StatusRunning {
		return false, "", nil
	}
	out, err := r.finishedAgentWaitView(taskID)
	return true, out, err
}

func (r *Registry) finishedAgentWaitView(taskID string) (string, error) {
	t, ok := r.Agents.Get(taskID)
	if !ok {
		return "", fmt.Errorf("agent task not found")
	}
	view := taskView(t, true)
	view["waited"] = true
	return mustJSON(view), nil
}

func (r *Registry) runningAgentWaitView(taskID, note string) (string, error) {
	t, ok := r.Agents.Get(taskID)
	if !ok {
		return "", fmt.Errorf("agent task not found")
	}
	view := taskView(t, false)
	view["waited"] = true
	view["note"] = note
	return mustJSON(view), nil
}

// taskView is the poll-facing shape. detail=false omits bulky command/prompt while running.
func taskView(t *agentproc.Task, detail bool) map[string]interface{} {
	if t == nil {
		return map[string]interface{}{"error": "nil task"}
	}
	out := map[string]interface{}{
		"agent_task_id": t.ID,
		"status":        t.Status,
		"format":        t.Format,
		"cwd":           t.CWD,
		"pid":           t.PID,
		"started_at":    t.StartedAt.Format(time.RFC3339),
	}
	if t.EndedAt != nil {
		out["ended_at"] = t.EndedAt.Format(time.RFC3339)
	}
	if t.ExitCode != nil {
		out["exit_code"] = *t.ExitCode
	}
	if t.Error != "" {
		out["error"] = t.Error
	}
	if t.Progress != nil {
		out["progress"] = t.Progress
		if t.Progress.StuckHint {
			out["note"] = "stuck_hint: no liveness signal advanced for stuck_after_sec (stuck_reason lists each signal measured). " +
				"Prefer kill+retry with tighter prompt/extra_args. " +
				"Kill: {\"task_id\":\"" + t.ID + "\",\"kill\":true}."
		}
	}
	if t.Result != nil {
		out["result"] = t.Result
	}
	// Full command/prompt only when detail requested or task finished (result may need command for debug)
	if detail || t.Status != agentproc.StatusRunning {
		out["command"] = t.Command
		out["prompt_preview"] = contextPreview(t)
	} else {
		out["command_preview"] = commandPreview(t.Command)
		out["prompt_preview"] = contextPreview(t)
	}
	if t.ContextMarker != "" {
		out["context"] = t.ContextMarker
	}
	if t.EnvMode != "" {
		out["env_mode"] = t.EnvMode
	}
	return out
}

func commandPreview(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	// Show binary + flags, hide long -p prompt body
	var parts []string
	skipNext := false
	for i, a := range argv {
		if skipNext {
			skipNext = false
			parts = append(parts, "…")
			continue
		}
		if a == "-p" || a == "--prompt" {
			parts = append(parts, a)
			skipNext = true
			continue
		}
		if i == 0 {
			parts = append(parts, a)
			continue
		}
		if len(a) > 48 {
			parts = append(parts, a[:45]+"…")
		} else {
			parts = append(parts, a)
		}
	}
	s := strings.Join(parts, " ")
	return truncateStr(s, 160)
}

func contextPreview(t *agentproc.Task) string {
	if t == nil {
		return ""
	}
	p := truncateStr(t.Prompt, 160)
	if t.ContextMarker != "" && t.ContextMarker != "none" {
		if p == "" {
			return "context: " + t.ContextMarker
		}
		return "context: " + t.ContextMarker + " | " + p
	}
	return p
}

func (r *Registry) assembleAgentContext(tc *TurnContext, raw interface{}, maxChars int, prompt string) (block, marker string) {
	call, err := agentproc.ParseContextArg(raw)
	if err != nil {
		call = agentproc.ContextSpec{}
	}
	if maxChars > 0 {
		call.MaxChars = maxChars
		call.Set = true
	}
	var sessionSpec agentproc.ContextSpec
	if tc != nil && tc.SubprocessContext != nil {
		sessionSpec = tc.SubprocessContext()
	}
	fallback := agentproc.DefaultContextSpec()
	if r.Agents != nil {
		fallback = r.Agents.Config().GlobalContextSpec()
	}
	spec := agentproc.ResolveContextSpecWithPrompt(call, sessionSpec, fallback, prompt)
	in := agentproc.ContextInputs{Prompt: prompt, SessionID: ""}
	if tc != nil {
		in.SessionID = tc.SessionID
		if tc.HistoryTurns != nil {
			in.Turns = tc.HistoryTurns()
		}
		if tc.ReadPaths != nil {
			for p := range tc.ReadPaths {
				in.ReadPaths = append(in.ReadPaths, p)
			}
		}
	}
	if containsSource(spec.Sources, "memory") && r != nil {
		q := agentproc.MemorySeedQuery(prompt, in.Turns)
		in.MemoryHits = r.MemoryHits(q, agentproc.MemoryTopK)
	}
	b := agentproc.Assemble(spec, in)
	return b.Text, b.Marker
}

func containsSource(src []string, name string) bool {
	for _, s := range src {
		if s == name {
			return true
		}
	}
	return false
}

func truncateStr(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
