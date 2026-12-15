package agentproc

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"

	"github.com/google/uuid"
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
	if req.CWD != "" {
		argv = append(argv, "-C", req.CWD)
	}
	model, sandbox := req.Model, ""
	if cfg.AutoApproveEnabled() {
		argv = append(argv, "-c", `approval_policy="never"`)
		sandbox = "workspace-write"
	}

	// Codex accepts repeated config and image arguments. Keep their order
	// and values intact, resolving only singleton options across aliases.
	args := append([]string(nil), cfg.DefaultArgs...)
	args = append(args, filterExtra(req.ExtraArgs, codexExtraAllow)...)
	for i := 0; i < len(args); i++ {
		key, value, inline := strings.Cut(args[i], "=")
		switch key {
		case "-m", "--model", "-s", "--sandbox":
			if !inline {
				if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
					return nil, fmt.Errorf("codex: missing value for %s", key)
				}
				i++
				value = args[i]
			}
			if key == "-m" || key == "--model" {
				model = value
			} else {
				sandbox = value
			}
		default:
			argv = append(argv, args[i])
		}
	}
	if model != "" {
		argv = append(argv, "--model="+model)
	}
	if sandbox != "" {
		argv = append(argv, "--sandbox="+sandbox)
	}
	argv = withSessionID(argv, req, cfg)
	return append(argv, "--", req.Prompt), nil
}

// Only operator defaults may change the work root, sandbox or arbitrary config.
var codexExtraAllow = map[string]bool{
	"--model": true, "-m": true, "--image": true, "-i": true,
	"--output-schema": true, "--oss": true, "--ephemeral": true,
}

func (codexDriver) Parse(stdout, stderr string, exitCode int) Result {
	r := Result{
		Format:     "codex",
		OK:         exitCode == 0,
		ExitCode:   exitCode,
		StderrTail: tail(stderr, 2000),
	}
	s := strings.TrimSpace(stdout)
	var lastErr string
	var events, final bool
	for line := range strings.SplitSeq(s, "\n") {
		var obj map[string]interface{}
		if json.Unmarshal([]byte(line), &obj) != nil {
			continue
		}
		switch firstString(obj, "type") {
		case "thread.started", "item.started", "item.updated", "token_count":
		case "turn.started":
			r.Summary, lastErr, final = "", "", false
		case "item.completed":
			item, _ := obj["item"].(map[string]interface{})
			if item["type"] == "agent_message" {
				phase := firstString(item, "phase")
				text := firstString(item, "text")
				if text != "" && (phase == "final_answer" || (phase == "" && !final)) {
					r.Summary, final = text, phase == "final_answer"
				}
			}
		case "error", "turn.failed":
			nested, _ := obj["error"].(map[string]interface{})
			msg := firstString(nested, "message")
			if msg == "" {
				msg = firstString(obj, "message", "error")
			}
			if msg != "" {
				lastErr = msg
			}
			if obj["type"] == "turn.failed" {
				r.OK = false
				if lastErr == "" {
					lastErr = "codex turn failed"
				}
			}
		case "turn.completed":
			// Transport errors can precede a successful retry.
			if r.OK {
				lastErr = ""
			}
		default:
			continue
		}
		events = true
		r.Raw = obj
	}
	if !events {
		r.Summary = s
	} else if lastErr != "" && (!r.OK || r.Summary == "") {
		r.OK, r.Error = false, lastErr
	}
	return r
}

// Codex allocates its own ID. Only interpolate canonical UUIDs into file globs.
func codexThreadID(stdout string) string {
	for line := range strings.SplitSeq(stdout, "\n") {
		var event struct {
			Type string `json:"type"`
			ID   string `json:"thread_id"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Type == "thread.started" {
			if id, err := uuid.Parse(event.ID); err == nil && id.String() == event.ID {
				return event.ID
			}
		}
	}
	return ""
}
