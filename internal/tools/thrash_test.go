package tools

import (
	"strings"
	"testing"
)

func TestIsPureSleepCommand(t *testing.T) {
	yes := []string{"sleep 2", "sleep 3", "  timeout 5  ", "sleep 1.5", "SLEEP 2"}
	no := []string{"sleep 2 && echo hi", "echo sleep 2", "python -c 'import time; time.sleep(2)'", "ls"}
	for _, c := range yes {
		if !IsPureSleepCommand(c) {
			t.Errorf("expected pure sleep: %q", c)
		}
	}
	for _, c := range no {
		if IsPureSleepCommand(c) {
			t.Errorf("expected not pure sleep: %q", c)
		}
	}
}

func TestAntiRepeatConsecutive(t *testing.T) {
	r := &Registry{
		Thrash:    ThrashPolicy{AntiRepeatN: 3, StuckEscalateK: 3, BlockSleepShell: true, EvalMutateMax: 5},
		ThrashSet: true,
	}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	args := `{"command":"echo hello"}`

	// First two OK
	for i := 0; i < 2; i++ {
		if err := r.preflightThrash("shell_execute", args, tc); err != nil {
			t.Fatalf("iter %d preflight: %v", i, err)
		}
		r.postflightThrash("shell_execute", args, "ok", tc)
	}
	// Third consecutive same fingerprint → block
	err := r.preflightThrash("shell_execute", args, tc)
	if err == nil || !strings.Contains(err.Error(), "anti-repeat") {
		t.Fatalf("expected anti-repeat, got %v", err)
	}
}

func TestSleepBlocked(t *testing.T) {
	r := &Registry{
		Thrash:    DefaultThrashPolicy(),
		ThrashSet: true,
	}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	err := r.preflightThrash("shell_execute", `{"command":"sleep 2"}`, tc)
	if err == nil || !strings.Contains(err.Error(), "sleep-only") {
		t.Fatalf("expected sleep block: %v", err)
	}
}

func TestEscalateLockBlocksClick(t *testing.T) {
	r := &Registry{
		Thrash:    DefaultThrashPolicy(),
		ThrashSet: true,
	}
	tc := &TurnContext{ReadPaths: map[string]bool{}, Thrash: &ThrashState{EscalateLock: true}}
	err := r.preflightThrash("computer_desktop_act", `{"action":"click","x":10,"y":20,"button":"1"}`, tc)
	if err == nil || !strings.Contains(err.Error(), "escalate lock") {
		t.Fatalf("expected escalate lock: %v", err)
	}
	// screenshot still allowed
	if err := r.preflightThrash("computer_screenshot", `{}`, tc); err != nil {
		t.Fatalf("screenshot should be allowed: %v", err)
	}
}

// TestEscalateLockBlocksType covers field report peer-gui-loop-report
// (2026-09-23): the escalate lock only ever hard-blocked click, so a stuck
// type loop ran unimpeded. isComputerClickClass must also gate type.
func TestEscalateLockBlocksType(t *testing.T) {
	r := &Registry{
		Thrash:    DefaultThrashPolicy(),
		ThrashSet: true,
	}
	tc := &TurnContext{ReadPaths: map[string]bool{}, Thrash: &ThrashState{EscalateLock: true}}
	err := r.preflightThrash("computer_desktop_act", `{"action":"type","text":"dir"}`, tc)
	if err == nil || !strings.Contains(err.Error(), "escalate lock") {
		t.Fatalf("expected escalate lock to block type, got %v", err)
	}
	// key is unaffected — only click/type are the click-class
	if err := r.preflightThrash("computer_desktop_act", `{"action":"key","key":"Return"}`, tc); err != nil {
		t.Fatalf("key should not be blocked by escalate lock: %v", err)
	}
}

func TestComputerFailStreakEscalate(t *testing.T) {
	r := &Registry{
		Thrash:    DefaultThrashPolicy(),
		ThrashSet: true,
	}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	for i := 0; i < 3; i++ {
		// different args so anti-repeat doesn't fire first
		args := `{"action":"click_text","text":"foo` + string(rune('a'+i)) + `"}`
		r.postflightThrash("computer_browser_act", args, "error: not_found", tc)
	}
	if tc.Thrash == nil || !tc.Thrash.EscalateLock {
		t.Fatal("expected escalate lock after 3 computer failures")
	}
}

func TestLocalBrowserFailStreakEscalate(t *testing.T) {
	r := &Registry{Thrash: DefaultThrashPolicy(), ThrashSet: true}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	for i := 0; i < 3; i++ {
		args := `{"action":"click_text","text":"foo` + string(rune('a'+i)) + `"}`
		r.postflightThrash("browser_act", args, "error: not_found", tc)
	}
	if tc.Thrash == nil || !tc.Thrash.EscalateLock {
		t.Fatal("expected escalate lock after 3 local browser failures")
	}
}

func TestEscalateLockBlocksLocalBrowserClick(t *testing.T) {
	r := &Registry{Thrash: DefaultThrashPolicy(), ThrashSet: true}
	tc := &TurnContext{ReadPaths: map[string]bool{}, Thrash: &ThrashState{EscalateLock: true}}
	err := r.preflightThrash("browser_act", `{"action":"click_button","text":"Save"}`, tc)
	if err == nil || !strings.Contains(err.Error(), "escalate lock") {
		t.Fatalf("expected escalate lock: %v", err)
	}
	if err := r.preflightThrash("browser_snapshot", `{}`, tc); err != nil {
		t.Fatalf("snapshot should be allowed: %v", err)
	}
}

func TestLocalBrowserEvalMutateCap(t *testing.T) {
	r := &Registry{Thrash: ThrashPolicy{EvalMutateMax: 2, StuckEscalateK: 3}, ThrashSet: true}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	args := `{"action":"eval","text":"document.querySelector('x').click()"}`
	for i := 0; i < 2; i++ {
		if err := r.preflightThrash("browser_act", args, tc); err != nil {
			t.Fatalf("iter %d: %v", i, err)
		}
		r.postflightThrash("browser_act", args, "ok", tc)
	}
	if err := r.preflightThrash("browser_act", args, tc); err == nil || !strings.Contains(err.Error(), "eval-mutate") {
		t.Fatalf("expected eval-mutate cap, got %v", err)
	}
}

func TestLocalBrowserWaitStreak(t *testing.T) {
	r := &Registry{Thrash: DefaultThrashPolicy(), ThrashSet: true}
	tc := &TurnContext{ReadPaths: map[string]bool{}, Thrash: &ThrashState{WaitStreak: 5}}
	err := r.preflightThrash("browser_act", `{"action":"wait","text":"Inbox"}`, tc)
	if err == nil || !strings.Contains(err.Error(), "wait budget") {
		t.Fatalf("expected wait budget, got %v", err)
	}
}

func TestLocalBrowserBotWallFail(t *testing.T) {
	if !isComputerFailResult(`{"ok":false,"bot_wall":true}`) {
		t.Fatal("bot_wall should count as fail")
	}
	if !isComputerTool("browser_act") || !isComputerTool("browser_ensure") {
		t.Fatal("browser_* should be the computer escalate family")
	}
	fp := ToolFingerprint("browser_act", `{"action":"click_button","text":"Save"}`)
	if !strings.Contains(fp, "click_button") {
		t.Fatalf("fingerprint %s", fp)
	}
}

func TestIsEvalMutate(t *testing.T) {
	if !isEvalMutate(`document.querySelector('x').click()`) {
		t.Fatal("click should be mutate")
	}
	if isEvalMutate(`return {url: location.href, text: document.body.innerText}`) {
		t.Fatal("read-only should not be mutate")
	}
}

func TestFingerprintDesktopClick(t *testing.T) {
	a := ToolFingerprint("computer_desktop_act", `{"action":"click","x":100,"y":200,"button":"1","computer_id":"rinux"}`)
	b := ToolFingerprint("computer_desktop_act", `{"action":"click","x":100,"y":200,"button":"1","computer_id":"other"}`)
	if a != b {
		t.Fatalf("computer_id should be ignored: %q vs %q", a, b)
	}
}

func TestNearDupDesktopClick(t *testing.T) {
	r := &Registry{Thrash: DefaultThrashPolicy(), ThrashSet: true}
	tc := &TurnContext{
		ReadPaths:  map[string]bool{},
		LastClickX: 695, LastClickY: 158, LastClickSet: true,
		Thrash: &ThrashState{
			Events: []FingerprintEvent{
				{FP: "click|695|158|1", Name: "computer_desktop_act", OK: true},
				{FP: "click|700|155|1", Name: "computer_desktop_act", OK: true},
			},
		},
	}
	err := r.preflightThrash("computer_desktop_act", `{"action":"click","x":685,"y":156,"button":"1"}`, tc)
	if err == nil {
		t.Fatal("expected near-dup block")
	}
	if !strings.Contains(err.Error(), "near-duplicate") {
		t.Fatalf("got %v", err)
	}
	if !tc.Thrash.EscalateLock {
		t.Fatal("expected escalate lock")
	}
}

// TestNearDupDesktopType is the type analog of TestNearDupDesktopClick — the
// exact loop from field report peer-gui-loop-report (2026-09-23): the same
// text retyped repeatedly with no way to tell it landed.
func TestNearDupDesktopType(t *testing.T) {
	r := &Registry{Thrash: DefaultThrashPolicy(), ThrashSet: true}
	fp := ToolFingerprint("computer_desktop_act", `{"action":"type","text":"Get-ChildItem C:\\Users"}`)
	tc := &TurnContext{
		ReadPaths: map[string]bool{},
		Thrash: &ThrashState{
			Events: []FingerprintEvent{
				{FP: fp, Name: "computer_desktop_act", OK: true},
				{FP: fp, Name: "computer_desktop_act", OK: true},
			},
		},
	}
	err := r.preflightThrash("computer_desktop_act", `{"action":"type","text":"Get-ChildItem C:\\Users"}`, tc)
	if err == nil {
		t.Fatal("expected near-dup type block")
	}
	if !strings.Contains(err.Error(), "near-duplicate") {
		t.Fatalf("got %v", err)
	}
	if !tc.Thrash.EscalateLock {
		t.Fatal("expected escalate lock")
	}
}

func TestIsComputerFailUIUnchanged(t *testing.T) {
	if !isComputerFailResult(`{"ok":false,"ui_unchanged":true}`) {
		t.Fatal("ui_unchanged should count as computer fail")
	}
	if !isComputerFailResult(`{"ok":false,"focus_changed":true}`) {
		t.Fatal("focus_changed should count as computer fail")
	}
}

func TestContinuePacket(t *testing.T) {
	tc := &TurnContext{Thrash: &ThrashState{
		LastURL:      "https://example.com",
		LastFailure:  "not_found",
		ToolNames:    []string{"computer_screenshot", "computer_desktop_act"},
		BanList:      []string{"shell_execute\x00{}"},
		EscalateLock: true,
	}}
	p := tc.ContinuePacket("near max iters")
	for _, want := range []string{"example.com", "not_found", "computer_screenshot", "Ban", "Escalate", "near max"} {
		if !strings.Contains(p, want) {
			t.Errorf("packet missing %q:\n%s", want, p)
		}
	}
}

func TestComputerHeavyShare(t *testing.T) {
	tc := &TurnContext{Thrash: &ThrashState{
		ToolNames: []string{
			"computer_screenshot", "computer_desktop_act", "shell_execute", "computer_browser_act",
		},
	}}
	// 3/4 = 0.75
	if s := tc.ComputerHeavyShare(20); s < 0.7 || s > 0.8 {
		t.Fatalf("share %v", s)
	}
}

func TestCallAgentPollExemptFromAntiRepeat(t *testing.T) {
	// Explicitly enable anti-repeat for this test (default is off).
	pol := DefaultThrashPolicy()
	pol.AntiRepeatN = 3
	r := &Registry{Thrash: pol, ThrashSet: true}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	args := `{"task_id":"0wc72t6c2z"}`
	for i := 0; i < 10; i++ {
		if err := r.preflightThrash("call_agent_process", args, tc); err != nil {
			t.Fatalf("poll %d should be exempt: %v", i, err)
		}
		r.postflightThrash("call_agent_process", args, `{"status":"running"}`, tc)
	}
	// Starting the same agent prompt thrice should still trip when anti-repeat is on
	start := `{"format":"grok","prompt":"do the same work again please"}`
	for i := 0; i < 2; i++ {
		if err := r.preflightThrash("call_agent_process", start, tc); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		r.postflightThrash("call_agent_process", start, `{"ok":true}`, tc)
	}
	if err := r.preflightThrash("call_agent_process", start, tc); err == nil || !strings.Contains(err.Error(), "anti-repeat") {
		t.Fatalf("identical start should anti-repeat: %v", err)
	}
}

func TestAntiRepeatOffByDefault(t *testing.T) {
	r := &Registry{Thrash: DefaultThrashPolicy(), ThrashSet: true}
	if r.Thrash.AntiRepeatN != 0 {
		t.Fatalf("default AntiRepeatN want 0 got %d", r.Thrash.AntiRepeatN)
	}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	args := `{"command":"curl -sS http://127.0.0.1/health"}`
	for i := 0; i < 5; i++ {
		if err := r.preflightThrash("shell_execute", args, tc); err != nil {
			t.Fatalf("identical poll should be allowed when anti-repeat off: %v", err)
		}
		r.postflightThrash("shell_execute", args, "ok", tc)
	}
}
