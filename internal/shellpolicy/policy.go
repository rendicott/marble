package shellpolicy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rendicott/marble/internal/config"
)

// SettingsSource reads string settings (DB or in-memory map).
type SettingsSource interface {
	SettingString(key, def string) string
	SettingInt(key string, def int) int
	SettingBool(key string, def bool) bool
}

// Policy enforces configurable shell allow/deny rules (ADR-0005).
type Policy struct {
	mu          sync.RWMutex
	Enabled     bool
	Mode        string // deny_list | allow_list
	Deny        []*regexp.Regexp
	Allow       []*regexp.Regexp
	AllowSudo   bool
	DefaultTO   time.Duration
	MaxTO       time.Duration
	MaxOutput   int
	CwdStrict   bool
	BlockMemory bool
	MemoryRoot  string // absolute --memory path
	Workspace   string
	DisableCLI  bool
	// SSHExecEnabled is the ssh_exec tool switch (default true). Independent of
	// shell_enabled: remote admin is not local shell risk.
	SSHExecEnabled bool
	// SSHExecHosts is an optional host allowlist. Empty means any host.
	SSHExecHosts []string
	src          SettingsSource
}

// DefaultDenyPatterns are seed deny regexes (catastrophic local disk + privilege).
// Normal workspace file deletion (e.g. rm file) is intentionally NOT blocked.
// Power-management and remote-admin commands (reboot, shutdown, su, …) are
// operator-authorized; catastrophic local-disk patterns remain.
var DefaultDenyPatterns = []string{
	`(?i)\brm\s+(-[a-zA-Z]*f[a-zA-Z]*\s+)?/\s*$`,
	`(?i)\brm\s+-[a-zA-Z]*r[a-zA-Z]*f[a-zA-Z]*\s+/`,
	`(?i)\brm\s+-[a-zA-Z]*f[a-zA-Z]*r[a-zA-Z]*\s+/`,
	`(?i)\bmkfs(\.\w+)?\b`,
	`(?i)\bdd\b.*\bof=/dev/`,
	`(?i)\b(sudo|pkexec|doas)\b`,
}

// New builds a policy from CLI-ish defaults; call Reload to pull DB settings.
func New(workspace, memoryRoot string, disableCLI bool, defaultTO, maxTO time.Duration) *Policy {
	p := &Policy{
		Enabled:        !disableCLI,
		Mode:           "deny_list",
		AllowSudo:      false,
		DefaultTO:      defaultTO,
		MaxTO:          maxTO,
		MaxOutput:      512 * 1024,
		CwdStrict:      true,
		BlockMemory:    true,
		MemoryRoot:     memoryRoot,
		Workspace:      workspace,
		DisableCLI:     disableCLI,
		SSHExecEnabled: true,
	}
	_ = p.setDenyPatterns(DefaultDenyPatterns)
	return p
}

// BindSettings attaches a settings source and reloads.
func (p *Policy) BindSettings(src SettingsSource) {
	p.mu.Lock()
	p.src = src
	p.mu.Unlock()
	p.Reload()
}

// Reload refreshes from settings source when present.
func (p *Policy) Reload() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.DisableCLI {
		p.Enabled = false
	}
	if p.src == nil {
		return
	}
	if p.DisableCLI {
		p.Enabled = false
	} else {
		p.Enabled = p.src.SettingBool("shell_enabled", true)
	}
	p.Mode = p.src.SettingString("shell_mode", "deny_list")
	if p.Mode != "allow_list" {
		p.Mode = "deny_list"
	}
	p.AllowSudo = p.src.SettingBool("shell_allow_sudo", false)
	p.DefaultTO = time.Duration(p.src.SettingInt("shell_default_timeout_sec", int(p.DefaultTO.Seconds()))) * time.Second
	p.MaxTO = time.Duration(p.src.SettingInt("shell_max_timeout_sec", int(p.MaxTO.Seconds()))) * time.Second
	p.MaxOutput = p.src.SettingInt("shell_max_output_bytes", p.MaxOutput)
	p.CwdStrict = p.src.SettingBool("shell_cwd_strict", true)
	p.BlockMemory = p.src.SettingBool("shell_block_memory_paths", true)
	p.SSHExecEnabled = p.src.SettingBool("ssh_exec_enabled", true)
	p.SSHExecHosts = parseSSHExecHosts(p.src.SettingString("ssh_exec_hosts", ""))

	denyJSON := p.src.SettingString("shell_deny_patterns", "")
	if denyJSON != "" {
		var pats []string
		if err := json.Unmarshal([]byte(denyJSON), &pats); err == nil && len(pats) > 0 {
			_ = p.setDenyPatterns(pats)
		}
	}
	allowJSON := p.src.SettingString("shell_allow_patterns", "[]")
	var allows []string
	_ = json.Unmarshal([]byte(allowJSON), &allows)
	p.Allow = nil
	for _, s := range allows {
		re, err := regexp.Compile(s)
		if err == nil {
			p.Allow = append(p.Allow, re)
		}
	}
}

func (p *Policy) setDenyPatterns(pats []string) error {
	p.Deny = p.Deny[:0]
	for _, s := range pats {
		re, err := regexp.Compile(s)
		if err != nil {
			return err
		}
		p.Deny = append(p.Deny, re)
	}
	return nil
}

// parseSSHExecHosts splits a comma/whitespace allowlist. Empty input means any host.
func parseSSHExecHosts(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	var out []string
	seen := map[string]bool{}
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		key := strings.ToLower(f)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, f)
	}
	return out
}

// SSHExecOn reports whether the ssh_exec tool is enabled.
func (p *Policy) SSHExecOn() bool {
	if p == nil {
		return true
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.SSHExecEnabled
}

// SSHHostAllowed reports whether host is permitted by ssh_exec_hosts.
// An empty allowlist permits any host.
func (p *Policy) SSHHostAllowed(host string) bool {
	if p == nil {
		return true
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.SSHExecHosts) == 0 {
		return true
	}
	want := strings.ToLower(strings.TrimSpace(host))
	for _, h := range p.SSHExecHosts {
		if strings.ToLower(h) == want {
			return true
		}
	}
	return false
}

// MatchDeny reports whether command matches a deny regex.
// Unlike Check, it does not enforce shell_enabled, allow_list, or memory-path
// rules — callers that only need the local-binary deny scan use this.
func (p *Policy) MatchDeny(command string) error {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return nil
	}
	for _, re := range p.Deny {
		if re.MatchString(cmd) {
			if p.AllowSudo && regexp.MustCompile(`(?i)\bsudo\b`).MatchString(cmd) &&
				strings.Contains(re.String(), "sudo") {
				continue
			}
			return fmt.Errorf("command blocked by shell deny policy (not retryable: it matches a deny rule; use a different approach or ask the operator)")
		}
	}
	return nil
}

// Check returns nil if command may run.
func (p *Policy) Check(command, cwdRel string) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.Enabled {
		return fmt.Errorf("shell is disabled")
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return fmt.Errorf("command is empty")
	}
	if p.Mode == "allow_list" {
		ok := false
		for _, re := range p.Allow {
			if re.MatchString(cmd) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("command not on shell allow list (not retryable: rewording will not help; use a different tool or ask the operator to allow it)")
		}
	} else {
		for _, re := range p.Deny {
			if re.MatchString(cmd) {
				// sudo special-case
				if p.AllowSudo && regexp.MustCompile(`(?i)\bsudo\b`).MatchString(cmd) &&
					strings.Contains(re.String(), "sudo") {
					continue
				}
				return fmt.Errorf("command blocked by shell deny policy (not retryable: it matches a deny rule; use a different approach or ask the operator)")
			}
		}
	}
	if p.BlockMemory && p.MemoryRoot != "" {
		if refsMemoryRoot(cmd, p.MemoryRoot) {
			return errors.New("command references the Marble memory directory (blocked, not retryable: no rewording of it will run). " +
				"Use memory_search / memory_fetch / memory_write for memory content. " + secretsHint())
		}
	}
	if p.CwdStrict && cwdRel != "" && cwdRel != "." {
		// path escape checked by resolve in tools
	}
	return nil
}

// refsMemoryRoot reports whether cmd names the memory root literally or via ~, $HOME or
// ${HOME}, after dropping quote characters and backslashes (so ".ma""rble" still matches).
// Best effort: indirection (a script that reads the path at runtime, a variable built in
// pieces) is not detectable from the command string.
func refsMemoryRoot(cmd, root string) bool {
	root = filepath.Clean(strings.TrimSpace(root))
	if root == "" || root == "." || root == "/" {
		return false
	}
	norm := strings.NewReplacer(`"`, "", `'`, "", `\`, "").Replace(cmd)
	forms := []string{root}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, err := filepath.Rel(home, root); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			forms = append(forms, "~/"+rel, "$HOME/"+rel, "${HOME}/"+rel)
		}
	}
	for _, f := range forms {
		if strings.Contains(norm, f) {
			return true
		}
	}
	return false
}

// ClampTimeout applies default/max rules. Returns timeout and optional hint.
func (p *Policy) ClampTimeout(requestedSec int) (time.Duration, string) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	def := p.DefaultTO
	if def <= 0 {
		def = 60 * time.Second
	}
	max := p.MaxTO
	if max <= 0 {
		max = 5 * time.Minute
	}
	if requestedSec <= 0 {
		return def, ""
	}
	d := time.Duration(requestedSec) * time.Second
	hint := ""
	if d > def {
		hint = "consider start_background_task for long-running jobs"
	}
	if d > max {
		return max, fmt.Sprintf("timeout clamped to %s; use start_background_task for longer jobs", max)
	}
	return d, hint
}

// ResolveCWD resolves cwd under workspace.
func (p *Policy) ResolveCWD(cwdRel string) (string, error) {
	p.mu.RLock()
	ws := p.Workspace
	strict := p.CwdStrict
	p.mu.RUnlock()
	if cwdRel == "" || cwdRel == "." {
		return ws, nil
	}
	if filepath.IsAbs(cwdRel) {
		if strict {
			abs, err := filepath.Abs(cwdRel)
			if err != nil {
				return "", err
			}
			if abs != ws && !strings.HasPrefix(abs, ws+string(os.PathSeparator)) {
				return "", fmt.Errorf("cwd outside workspace")
			}
			return abs, nil
		}
		return cwdRel, nil
	}
	clean := filepath.Clean(cwdRel)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("cwd escapes workspace")
	}
	full := filepath.Join(ws, clean)
	abs, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if abs != ws && !strings.HasPrefix(abs, ws+string(os.PathSeparator)) {
		return "", fmt.Errorf("cwd escapes workspace")
	}
	return abs, nil
}

// ShellBinary returns bash -lc or sh -c argv prefix.
func ShellBinary() (bin string, arg string) {
	if _, err := os.Stat("/bin/bash"); err == nil {
		return "/bin/bash", "-lc"
	}
	return "/bin/sh", "-c"
}

// secretsHint tells a caller that tried to read $MEMORY/env that it does not need to:
// Settings → Secrets are already exported into every shell this harness starts.
func secretsHint() string {
	names := config.SecretNames()
	msg := "Do not source $MEMORY/env: Settings → Secrets are already set in this shell's environment " +
		"(and in start_background_task / agent subprocesses). Reference them as \"$NAME\" in commands and scripts; " +
		"values are masked as [secret:NAME] in tool output"
	if len(names) == 0 {
		return msg + ". No secrets are configured."
	}
	return msg + ". Available: " + strings.Join(names, ", ") + "."
}
