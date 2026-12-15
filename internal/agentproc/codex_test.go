package agentproc

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCodexArgv(t *testing.T) {
	cfg := DriverConfig{Command: "/bin/true", DefaultArgs: []string{"-c", "a=1", "--config=b=2", "-m", "old"}}
	req := Request{CWD: "/tmp/a b", Prompt: "--help", Model: "base", ExtraArgs: []string{
		"--config", "approval_policy=always", "--sandbox=danger-full-access", "-C", "/", "--add-dir", "/",
		"-i", "a.png", "-i", "b.png", "--output-schema", "schema.json", "--model=new",
	}}
	got, err := (codexDriver{}).BuildArgv(req, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/bin/true", "exec", "--skip-git-repo-check", "--json", "-C", req.CWD,
		"-c", `approval_policy="never"`, "-c", "a=1", "--config=b=2", "-i", "a.png", "-i", "b.png",
		"--output-schema", "schema.json", "--model=new", "--sandbox=workspace-write", "--", req.Prompt}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	cfg.AutoApprove = new(bool)
	cfg.DefaultArgs = []string{"-s", "read-only"}
	got, err = (codexDriver{}).BuildArgv(Request{Prompt: "review", OutputFormat: "plain"}, cfg)
	want = []string{"/bin/true", "exec", "--skip-git-repo-check", "--sandbox=read-only", "--", "review"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestCodexParse(t *testing.T) {
	const (
		comment = `{"type":"item.completed","item":{"type":"agent_message","text":"checking","phase":"commentary"}}` + "\n"
		answer  = `{"type":"item.completed","item":{"type":"agent_message","text":"answer","phase":"final_answer"}}` + "\n"
		legacy  = `{"type":"item.completed","item":{"type":"agent_message","text":"legacy"}}` + "\n"
		retry   = `{"type":"error","message":"Reconnecting... 1/5"}` + "\n"
		usage   = `{"type":"token_count","info":{}}` + "\n"
		done    = `{"type":"turn.completed","usage":{"input_tokens":10}}` + "\n"
	)
	for _, tc := range []struct {
		name, stdout     string
		code             int
		summary, problem string
	}{
		{"interleaved", comment + `{"type":"item.started","item":{"type":"agent_message","text":"partial"}}
{"type":"item.completed","item":{"type":"command_execution","text":"output"}}
` + answer + comment + legacy + usage + done, 0, "answer", ""},
		{"last unphased", "noise\n{bad\n" + legacy + `{"type":"item.completed","item":{"type":"agent_message","text":"last"}}`, 0, "last", ""},
		{"retry", retry + `{"type":"item.completed","item":{"type":"error","message":"Reconnecting..."}}` + "\n" + answer + done, 0, "answer", ""},
		{"failed after commentary", comment + retry + `{"type":"turn.failed","error":{"message":"quota"}}`, 1, "", "quota"},
		{"failed despite zero exit", `{"type":"turn.failed","error":{"message":"quota"}}`, 0, "", "quota"},
		{"error only", `{"type":"error","message":"auth failed"}`, 1, "", "auth failed"},
		{"nested error", `{"type":"error","error":{"message":"offline"}}`, 0, "", "offline"},
		{"metadata only", usage + done, 0, "", ""},
		{"commentary only", comment, 0, "", ""},
		{"plain", "  hello\nworld  ", 0, "hello\nworld", ""},
		{"plain JSON", `{"result":"hello"}`, 0, `{"result":"hello"}`, ""},
		{"empty", "", 1, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := (codexDriver{}).Parse(tc.stdout, "diagnostic", tc.code)
			if r.OK != (tc.code == 0 && tc.problem == "") || r.Error != tc.problem || r.Summary != tc.summary || r.ExitCode != tc.code || r.StderrTail != "diagnostic" {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestCodexSessionState(t *testing.T) {
	const id = "019383d9-2b14-7aae-9b81-000000000001"
	if codexThreadID(`{"type":"thread.started","thread_id":"*"}`) != "" {
		t.Fatal("accepted wildcard")
	}
	home := t.TempDir()
	script := filepath.Join(home, "fake-codex")
	body := `#!/bin/sh
set -e
dir="$CODEX_HOME/sessions/2026/12/14"
mkdir -p "$dir"
echo '{}' > "$dir/rollout-2026-12-14T10-00-00-` + id + `.jsonl"
echo '{"type":"thread.started","thread_id":"` + id + `"}'
`
	if err := os.WriteFile(script, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	m, err := New(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.cfg.Drivers["codex"]
	cfg.Command = script
	cfg.Env = map[string]string{"CODEX_HOME": home}
	m.cfg.Drivers["codex"] = cfg
	task, err := m.StartBackground("s", Request{Format: "codex", Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-m.Done(task.ID):
	case <-time.After(5 * time.Second):
		t.Fatal("fake codex timed out")
	}
	got, ok := m.Get(task.ID)
	if !ok || got.AgentSessionID != id || !got.Progress.Signals[SigSessionState].Available {
		t.Fatalf("%+v", got)
	}
}
