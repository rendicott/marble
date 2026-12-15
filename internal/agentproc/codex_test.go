package agentproc

import (
	"strings"
	"testing"
)

func TestCodexArgvKeepsPromptLast(t *testing.T) {
	d := codexDriver{}
	tt := true
	argv, err := d.BuildArgv(Request{
		Prompt: "hello codex", CWD: "/tmp/x", OutputFormat: "json",
	}, DriverConfig{Command: "/bin/true", AutoApprove: &tt})
	if err != nil {
		t.Fatal(err)
	}
	if argv[len(argv)-1] != "hello codex" {
		t.Fatalf("%q", argv)
	}
	joined := strings.Join(argv, " ")
	// dedupeFlagsLastWins normalizes -C=path to "-C path"; check the value token.
	for _, want := range []string{"exec", "--json", "--skip-git-repo-check", "/tmp/x", "approval_policy"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
}

func TestCodexParseFinalMessage(t *testing.T) {
	d := codexDriver{}
	stdout := `{"type":"thread.started","thread_id":"abc"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"I'll check.","phase":"commentary"}}
{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"ls","status":"completed"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"FINAL_ANSWER","phase":"final_answer"}}
{"type":"turn.completed","usage":{"input_tokens":10}}`
	r := d.Parse(stdout, "", 0)
	if !r.OK || r.Summary != "FINAL_ANSWER" {
		t.Fatalf("%+v", r)
	}
}

func TestCodexParseErrorEvent(t *testing.T) {
	d := codexDriver{}
	stdout := `{"type":"error","message":"auth failed"}`
	r := d.Parse(stdout, "", 1)
	if r.OK || r.Error != "auth failed" {
		t.Fatalf("%+v", r)
	}
}
