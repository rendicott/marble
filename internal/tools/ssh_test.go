package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/shellpolicy"
)

func TestBuildSSHArgvQuotingAndTarget(t *testing.T) {
	argv, remote, err := buildSSHArgv(sshExecArgs{
		Host:    "web-1.example",
		Command: `echo 'hello world'`,
		User:    "admin",
		Port:    2222,
		CWD:     "/var/tmp/o'reilly",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantRemote := `cd '/var/tmp/o'"'"'reilly' && echo 'hello world'`
	if remote != wantRemote {
		t.Fatalf("remote %q want %q", remote, wantRemote)
	}
	want := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-p", "2222", "admin@web-1.example", wantRemote}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv %#v want %#v", argv, want)
	}
	// Command is one argv element: no local shell quoting of the payload.
	if argv[len(argv)-1] != wantRemote {
		t.Fatalf("command not a single argv element: %#v", argv)
	}

	argv, _, err = buildSSHArgv(sshExecArgs{Host: "box", Command: "reboot"})
	if err != nil {
		t.Fatal(err)
	}
	if argv[len(argv)-2] != "box" || argv[6] != "22" {
		t.Fatalf("default user/port: %#v", argv)
	}
}

func TestBuildSSHArgvRejectsLeadingDashAndBadHost(t *testing.T) {
	cases := []sshExecArgs{
		{Host: "-oProxyCommand=evil", Command: "true"},
		{Host: "ok", User: "-lroot", Command: "true"},
		{Host: "ok", Command: "-n"},
		{Host: "ok", Command: "true", CWD: "-tmp"},
		{Host: "user@host", Command: "true"},
		{Host: "host;id", Command: "true"},
		{Host: "ok", User: "a@b", Command: "true"},
		{Host: "ok", Command: "true", Port: 70000},
		{Host: "ok", Command: "true", Port: -1},
	}
	for _, a := range cases {
		if _, _, err := buildSSHArgv(a); err == nil {
			t.Errorf("expected reject: %+v", a)
		}
	}
}

func TestSSHExecDisabled(t *testing.T) {
	dir := t.TempDir()
	pol := shellpolicy.New(dir, dir, false, 5*time.Second, 10*time.Second)
	pol.SSHExecEnabled = false
	r := &Registry{Workspace: dir, MaxResultChars: 10000, Policy: pol}
	out := r.Execute("ssh_exec", `{"host":"box","command":"true"}`, nil)
	if !strings.Contains(out, "ssh_exec is disabled") {
		t.Fatalf("disabled path: %s", out)
	}
}

func TestSSHExecFakeBinary(t *testing.T) {
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv.txt")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"" + argvFile + "\"\n" +
		"echo fake-stdout\n" +
		"echo fake-stderr >&2\n" +
		"exit 7\n"
	sshPath := filepath.Join(dir, "ssh")
	if err := os.WriteFile(sshPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	pol := shellpolicy.New(dir, dir, false, 5*time.Second, 10*time.Second)
	r := &Registry{Workspace: dir, MaxResultChars: 10000, Policy: pol}

	obs := r.ExecuteObserved("ssh_exec", `{"host":"box.example","command":"reboot","user":"root","port":2200}`, nil)
	if obs.Err != nil {
		t.Fatalf("execute: %v text=%s", obs.Err, obs.Text)
	}
	var got map[string]interface{}
	if err := json.Unmarshal([]byte(obs.Text), &got); err != nil {
		t.Fatalf("json: %v text=%s", err, obs.Text)
	}
	if got["stdout"] != "fake-stdout\n" {
		t.Fatalf("stdout %#v", got["stdout"])
	}
	if got["stderr"] != "fake-stderr\n" {
		t.Fatalf("stderr %#v", got["stderr"])
	}
	if int(got["exit_code"].(float64)) != 7 {
		t.Fatalf("exit_code %#v", got["exit_code"])
	}

	raw, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	want := []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-p", "2200", "root@box.example", "reboot"}
	if strings.Join(lines, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("invoked argv %#v want %#v", lines, want)
	}
}

func TestSSHExecRegistered(t *testing.T) {
	for _, s := range allSpecs() {
		if s.Function.Name == "ssh_exec" {
			return
		}
	}
	t.Fatal("ssh_exec missing from allSpecs")
}
