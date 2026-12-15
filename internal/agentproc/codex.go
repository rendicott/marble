package agentproc

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// codexDriver adapts OpenAI Codex CLI (`codex exec`) to the Marble subprocess
// contract. Headless mode is `codex exec`; --json emits JSONL events where the
// final answer is an item.completed with item.type == "agent_message".
type codexDriver struct{}

func (codexDriver) Name() string       { return "codex" }
func (codexDriver) SupportsJSON() bool { return true }

func (codexDriver) BuildArgv(req Request, cfg DriverConfig) ([]string, error) {
	cmd := cfg.Command
	if cmd == "" {
		cmd = "codex"
	}
	path, err := exec.LookPath(cmd)
	if err != nil {
		return nil, fmt.Errorf("codex binary %q not found on PATH: %w", cmd, err)
	}
	argv := []string{path, "exec", "--skip-git-repo-check"}
	of := req.OutputFormat
	if of == "" {
		of = cfg.DefaultOutputFormat
	}
	if of == "" {
		of = "json"
	}
	if of == "json" {
		argv = append(argv, "--json")
	}
	// =-forms so dedupeFlagsLastWins pairs flag+value correctly (-c and
	// --sandbox are distinct keys and must not collapse into each other).
	if req.CWD != "" {
		argv = append(argv, "-C="+req.CWD)
	}
	if req.Model != "" {
		argv = append(argv, "-m", req.Model)
	}
	// Headless: never block on approval prompts. Codex's own workspace-write
	// sandbox stays on, so writes are confined to the cwd (plus /tmp) — the
	// same trust posture as claude --dangerously-skip-permissions.
	if cfg.AutoApproveEnabled() {
		argv = append(argv,
			"-c=approval_policy=\"never\"",
			"--sandbox=workspace-write",
		)
	}
	argv = append(argv, cfg.DefaultArgs...)
	argv = append(argv, filterExtra(req.ExtraArgs, codexExtraAllow)...)
	argv = dedupeFlagsLastWins(argv)
	argv = withSessionID(argv, req, cfg)
	argv = append(argv, req.Prompt)
	return argv, nil
}

func (codexDriver) Parse(stdout, stderr string, exitCode int) Result {
	r := Result{
		Format:     "codex",
		OK:         exitCode == 0,
		ExitCode:   exitCode,
		StderrTail: tail(stderr, 2000),
	}
	s := strings.TrimSpace(stdout)
	var final string
	var lastErr string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var obj map[string]interface{}
		if json.Unmarshal([]byte(line), &obj) != nil {
			continue
		}
		r.Raw = obj
		switch obj["type"] {
		case "item.completed":
			if item, ok := obj["item"].(map[string]interface{}); ok {
				if item["type"] == "agent_message" {
					if t, _ := item["text"].(string); strings.TrimSpace(t) != "" {
						final = t
					}
				}
			}
		case "error":
			if t := firstString(obj, "message", "error"); t != "" {
				lastErr = t
			}
		}
	}
	if final != "" {
		r.Summary = final
		return r
	}
	if lastErr != "" && exitCode != 0 {
		r.Error = lastErr
	}
	// Non-JSONL fallback (plain mode prints the answer plus a header block).
	r.Summary = s
	return r
}

var codexExtraAllow = map[string]bool{
	"--sandbox": true, "-s": true, "--model": true, "-m": true,
	"--config": true, "-c": true, "--image": true, "-i": true,
	"--output-schema": true, "--oss": true, "--ephemeral": true,
	"--dir": true, "-C": true, "--add-dir": true,
}
