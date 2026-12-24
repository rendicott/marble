package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rendicott/marble/internal/config"
)

// sshHostRE is the only host form ssh_exec will put on argv. It rejects flag
// smuggling (-J, -o, …) and user@host stuffed into the host field.
var sshHostRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// sshUserRE is a conservative remote username: no leading dash, no @, no spaces.
var sshUserRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type sshExecArgs struct {
	Host       string `json:"host"`
	Command    string `json:"command"`
	User       string `json:"user"`
	Port       int    `json:"port"`
	TimeoutSec int    `json:"timeout_sec"`
	CWD        string `json:"cwd"`
}

// sshExec runs COMMAND on HOST via the local ssh binary.
//
// Trust: the operator granted this harness the SSH keys. Remote hosts are not
// the local box, so the remote command string is not routed through
// shellpolicy.Check — local deny regexes matching reboot/su inside an
// `ssh host '…'` payload is the bug this tool exists to avoid. Argv is built
// directly (no bash -lc), so the remote command is one argv element and ssh's
// own remote shell handles it. Policy is consulted only for the local ssh
// invocation (deny scan of argv without the remote command) and for timeout
// clamps.
func (r *Registry) sshExec(argsJSON string, tc *TurnContext) (string, *ResultSummary, error) {
	var a sshExecArgs
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", nil, err
	}
	if r.Policy != nil && !r.Policy.SSHExecOn() {
		return "", nil, fmt.Errorf("ssh_exec is disabled (ssh_exec_enabled=false)")
	}

	argv, remote, err := buildSSHArgv(a)
	if err != nil {
		return "", nil, err
	}
	if r.Policy != nil && !r.Policy.SSHHostAllowed(a.Host) {
		return "", nil, fmt.Errorf("host %q is not on the ssh_exec_hosts allowlist", a.Host)
	}

	// Local ssh binary only: deny-scan argv without the remote command so a
	// stored reboot/su pattern cannot re-block remote admin. Cheap, and the
	// local tokens are fixed flags plus a validated host.
	if r.Policy != nil {
		local := strings.Join(argv[:len(argv)-1], " ")
		if err := r.Policy.MatchDeny(local); err != nil {
			return "", nil, err
		}
	}

	timeout := 60 * time.Second
	hint := ""
	maxOut := 512 * 1024
	if r.Policy != nil {
		timeout, hint = r.Policy.ClampTimeout(a.TimeoutSec)
		if r.Policy.MaxOutput > 0 {
			maxOut = r.Policy.MaxOutput
		}
	} else if a.TimeoutSec > 0 {
		timeout = time.Duration(a.TimeoutSec) * time.Second
	}

	parent := context.Background()
	if tc != nil && tc.Ctx != nil {
		parent = tc.Ctx
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = config.ChildEnv(nil)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &capWriter{buf: &stdout, max: maxOut}
	cmd.Stderr = &capWriter{buf: &stderr, max: maxOut}

	start := time.Now()
	if err = cmd.Start(); err != nil {
		return "", nil, err
	}
	waitDone := make(chan struct{})
	go killProcessGroupOnDone(ctx, cmd, waitDone)
	err = cmd.Wait()
	close(waitDone)
	dur := time.Since(start)

	exit := 0
	killed := false
	killedStop := false
	if ctx.Err() != nil {
		killed = true
		killProcessGroup(cmd)
		exit = -1
		if parent.Err() != nil && parent.Err() != context.DeadlineExceeded {
			killedStop = true
		}
	} else if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exit = ee.ExitCode()
			err = nil
		} else {
			return "", sshRunSummary(exit, dur, killed, killedStop, &stdout, &stderr, timeout), err
		}
	}

	result := map[string]interface{}{
		"host":           a.Host,
		"command":        remote,
		"exit_code":      exit,
		"stdout":         stdout.String(),
		"stderr":         stderr.String(),
		"duration_ms":    dur.Milliseconds(),
		"killed_timeout": killed && !killedStop,
		"killed_stop":    killedStop,
		"timed_out":      killed,
		"timeout_sec":    int(timeout / time.Second),
	}
	if a.User != "" {
		result["user"] = a.User
	}
	port := a.Port
	if port <= 0 {
		port = 22
	}
	result["port"] = port
	if hint != "" {
		result["note"] = hint
	}
	b, mErr := json.MarshalIndent(result, "", "  ")
	if mErr != nil {
		return "", sshRunSummary(exit, dur, killed, killedStop, &stdout, &stderr, timeout), mErr
	}
	return string(b), sshRunSummary(exit, dur, killed, killedStop, &stdout, &stderr, timeout), nil
}

func sshRunSummary(exit int, dur time.Duration, killed, killedStop bool, stdout, stderr *bytes.Buffer, timeout time.Duration) *ResultSummary {
	return shellRunSummary(exit, dur, killed, killedStop, stdout, stderr, timeout)
}

// buildSSHArgv returns the local ssh argv and the remote command string that
// is passed as the last argv element. No local shell interpolates COMMAND.
func buildSSHArgv(a sshExecArgs) (argv []string, remote string, err error) {
	host := strings.TrimSpace(a.Host)
	user := strings.TrimSpace(a.User)
	cwd := strings.TrimSpace(a.CWD)
	command := a.Command
	if host == "" {
		return nil, "", fmt.Errorf("host is required")
	}
	if strings.TrimSpace(command) == "" {
		return nil, "", fmt.Errorf("command is required")
	}
	for _, s := range []string{host, user, cwd, command} {
		if strings.HasPrefix(s, "-") {
			return nil, "", fmt.Errorf("ssh_exec rejects arguments that start with '-'")
		}
	}
	if !sshHostRE.MatchString(host) {
		return nil, "", fmt.Errorf("host must match %s", sshHostRE.String())
	}
	if user != "" && !sshUserRE.MatchString(user) {
		return nil, "", fmt.Errorf("user must match %s", sshUserRE.String())
	}
	port := a.Port
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return nil, "", fmt.Errorf("port must be 1–65535")
	}

	remote = command
	if cwd != "" && cwd != "." {
		remote = "cd " + posixSingleQuote(cwd) + " && " + command
	}

	target := host
	if user != "" {
		target = user + "@" + host
	}
	argv = []string{
		"ssh",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10",
		"-p", strconv.Itoa(port),
		target,
		remote,
	}
	return argv, remote, nil
}

// posixSingleQuote wraps s for a POSIX remote shell.
func posixSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
