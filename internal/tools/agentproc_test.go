package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/agentproc"
)

func TestCallAgentProcessBackgroundWaitDefault(t *testing.T) {
	r, tc := testAgentRegistry(t, "#!/bin/sh\necho '{\"result\":\"hello from agent\"}'\n")
	start := time.Now()
	out, err := r.callAgentProcess(`{"format":"grok","prompt":"hi","background":true}`, tc)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("wait took too long: %s", time.Since(start))
	}
	var got map[string]interface{}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("json: %v body=%s", err, out)
	}
	status, _ := got["status"].(string)
	if status != string(agentproc.StatusExited) && status != string(agentproc.StatusFailed) && status != string(agentproc.StatusKilled) {
		t.Fatalf("want terminal status, got %s body=%s", status, out)
	}
	if got["waited"] != true {
		t.Fatalf("want waited=true: %s", out)
	}
	res, _ := got["result"].(map[string]interface{})
	if res == nil {
		t.Fatalf("missing result: %s", out)
	}
	if summary, _ := res["summary"].(string); summary != "hello from agent" {
		t.Fatalf("summary %q body=%s", summary, out)
	}
	id, _ := got["agent_task_id"].(string)
	if id == "" {
		t.Fatalf("missing agent_task_id: %s", out)
	}
	if r.IsAgentAwaited(id) {
		t.Fatal("awaited flag should be cleared after the call returns")
	}
}

func TestCallAgentProcessBackgroundWaitFalseReturnsImmediately(t *testing.T) {
	r, tc := testAgentRegistry(t, "#!/bin/sh\nsleep 0.4\necho '{\"result\":\"later\"}'\n")
	start := time.Now()
	out, err := r.callAgentProcess(`{"format":"grok","prompt":"hi","background":true,"wait":false}`, tc)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 300*time.Millisecond {
		t.Fatalf("wait:false should return immediately, took %s", time.Since(start))
	}
	var got map[string]interface{}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("json: %v body=%s", err, out)
	}
	if got["status"] != string(agentproc.StatusRunning) {
		t.Fatalf("want running, got %s", out)
	}
	id, _ := got["agent_task_id"].(string)
	if id == "" {
		t.Fatalf("missing agent_task_id: %s", out)
	}
	if r.IsAgentAwaited(id) {
		t.Fatal("detached task must not be marked awaited")
	}
	select {
	case <-r.Agents.Done(id):
	case <-time.After(time.Second):
		t.Fatal("detached task never finished")
	}
}

func TestCallAgentProcessAwaitedFlagWhileWaiting(t *testing.T) {
	r, tc := testAgentRegistry(t, "#!/bin/sh\nsleep 0.4\necho '{\"result\":\"held\"}'\n")
	done := make(chan string, 1)
	errc := make(chan error, 1)
	go func() {
		out, err := r.callAgentProcess(`{"format":"grok","prompt":"hi","background":true}`, tc)
		if err != nil {
			errc <- err
			return
		}
		done <- out
	}()

	deadline := time.Now().Add(time.Second)
	var id string
	for time.Now().Before(deadline) {
		for _, task := range r.Agents.List(tc.SessionID) {
			if r.IsAgentAwaited(task.ID) {
				id = task.ID
				break
			}
		}
		if id != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("awaited flag was not set while waiting")
	}

	select {
	case err := <-errc:
		t.Fatal(err)
	case out := <-done:
		var got map[string]interface{}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("json: %v body=%s", err, out)
		}
		if got["status"] != string(agentproc.StatusExited) {
			t.Fatalf("want exited: %s", out)
		}
	case <-time.After(time.Second):
		t.Fatal("wait call did not return")
	}
	if r.IsAgentAwaited(id) {
		t.Fatal("awaited flag should be cleared after the call returns")
	}
}

func testAgentRegistry(t *testing.T, scriptBody string) (*Registry, *TurnContext) {
	t.Helper()
	ws := t.TempDir()
	mem := t.TempDir()
	script := filepath.Join(t.TempDir(), "fake-grok")
	if err := os.WriteFile(script, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := agentproc.DefaultConfig()
	aa := true
	cfg.Drivers["grok"] = agentproc.DriverConfig{
		Enabled: true, Command: script, DefaultOutputFormat: "json", AutoApprove: &aa,
	}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(agentproc.ConfigPath(mem), b, 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := agentproc.New(mem, ws)
	if err != nil {
		t.Fatal(err)
	}
	r := &Registry{Workspace: ws, Memory: mem, Agents: m, MaxResultChars: 10000}
	tc := &TurnContext{SessionID: "sess-wait", SessionKind: "user", ReadPaths: map[string]bool{}}
	return r, tc
}
