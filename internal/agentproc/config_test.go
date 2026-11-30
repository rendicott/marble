package agentproc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveAndSetContext(t *testing.T) {
	dir := t.TempDir()
	path := ConfigPath(dir)
	cfg := DefaultConfig()
	cfg.Context = ContextConfig{Default: []string{"none"}, MaxChars: 8000}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Context.Default) != 1 || got.Context.Default[0] != "none" || got.Context.MaxChars != 8000 {
		t.Fatalf("%+v", got.Context)
	}
	m, err := New(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetContext(ContextConfig{Default: []string{"full", "memory"}, MaxChars: 16000}); err != nil {
		t.Fatal(err)
	}
	live := m.Config().GlobalContextSpec()
	if live.Sources[0] != "full" || live.MaxChars != 16000 {
		t.Fatalf("%+v", live)
	}
	if _, err := os.Stat(filepath.Join(dir, "agent_process.json")); err != nil {
		t.Fatal(err)
	}
}

func TestValidateLimits(t *testing.T) {
	if err := ValidateLimits(Limits{DefaultTimeoutSec: 900, MaxTimeoutSec: 3600}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateLimits(Limits{DefaultTimeoutSec: 60, MaxTimeoutSec: 60}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateLimits(Limits{DefaultTimeoutSec: 7200, MaxTimeoutSec: 7200}); err != nil {
		t.Fatal(err)
	}
	reject := []Limits{
		{DefaultTimeoutSec: 0, MaxTimeoutSec: 1800},
		{DefaultTimeoutSec: -1, MaxTimeoutSec: 1800},
		{DefaultTimeoutSec: 59, MaxTimeoutSec: 1800},
		{DefaultTimeoutSec: 7201, MaxTimeoutSec: 7201},
		{DefaultTimeoutSec: 900, MaxTimeoutSec: 0},
		{DefaultTimeoutSec: 900, MaxTimeoutSec: -5},
		{DefaultTimeoutSec: 900, MaxTimeoutSec: 59},
		{DefaultTimeoutSec: 900, MaxTimeoutSec: 7201},
		{DefaultTimeoutSec: 3600, MaxTimeoutSec: 900},
	}
	for _, l := range reject {
		err := ValidateLimits(l)
		if err == nil {
			t.Fatalf("accepted %+v", l)
		}
		msg := err.Error()
		nonPositive := l.DefaultTimeoutSec <= 0 || l.MaxTimeoutSec <= 0
		if nonPositive && (!strings.Contains(msg, "60") || !strings.Contains(msg, "7200")) {
			t.Fatalf("zero/negative error should state the valid range, got %q for %+v", msg, l)
		}
		if l.MaxTimeoutSec >= minAgentTimeoutSec && l.DefaultTimeoutSec >= minAgentTimeoutSec &&
			l.MaxTimeoutSec <= maxAgentTimeoutSec && l.DefaultTimeoutSec <= maxAgentTimeoutSec &&
			l.MaxTimeoutSec < l.DefaultTimeoutSec {
			if !strings.Contains(msg, "max_timeout_sec") || !strings.Contains(msg, "default_timeout_sec") {
				t.Fatalf("comparison error should name both fields, got %q", msg)
			}
		}
	}
}

func TestManagerSetLimitsPersists(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.DefaultTimeoutSec = 120
	cfg.MaxTimeoutSec = 240
	cfg.MaxPerSession = 3
	cfg.StuckKill = true
	cfg.SystemAgentsEnabled = true
	cfg.EnvMode = EnvModeInherit
	cfg.Context = ContextConfig{Default: []string{"compact"}, MaxChars: 4000}
	grok := cfg.Drivers["grok"]
	grok.Command = "grok-custom"
	cfg.Drivers["grok"] = grok
	if err := Save(ConfigPath(dir), cfg); err != nil {
		t.Fatal(err)
	}
	m, err := New(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetLimits(Limits{DefaultTimeoutSec: 900, MaxTimeoutSec: 3600}); err != nil {
		t.Fatal(err)
	}
	// A request above the new cap clamps; a request of 0 uses the new default.
	// Both read m.cfg at call time, so no process restart is required.
	if got := m.clampTimeout(9000); got != 3600*time.Second {
		t.Fatalf("clamp after SetLimits: %s", got)
	}
	if got := m.clampTimeout(0); got != 900*time.Second {
		t.Fatalf("default after SetLimits: %s", got)
	}
	live := m.Config()
	if live.DefaultTimeoutSec != 900 || live.MaxTimeoutSec != 3600 {
		t.Fatalf("live config %+v", live)
	}
	b, err := os.ReadFile(ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var raw Config
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.DefaultTimeoutSec != 900 || raw.MaxTimeoutSec != 3600 {
		t.Fatalf("disk timeouts default=%d max=%d", raw.DefaultTimeoutSec, raw.MaxTimeoutSec)
	}
	if raw.MaxPerSession != 3 || !raw.StuckKill || !raw.SystemAgentsEnabled {
		t.Fatalf("other keys lost: max_per_session=%d stuck_kill=%v system=%v", raw.MaxPerSession, raw.StuckKill, raw.SystemAgentsEnabled)
	}
	if raw.EnvMode != EnvModeInherit {
		t.Fatalf("env_mode lost: %q", raw.EnvMode)
	}
	if len(raw.Context.Default) != 1 || raw.Context.Default[0] != "compact" || raw.Context.MaxChars != 4000 {
		t.Fatalf("context lost: %+v", raw.Context)
	}
	if raw.Drivers["grok"].Command != "grok-custom" {
		t.Fatalf("driver lost: %+v", raw.Drivers["grok"])
	}
	got, err := Load(ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultTimeoutSec != 900 || got.MaxTimeoutSec != 3600 {
		t.Fatalf("reloaded timeouts default=%d max=%d", got.DefaultTimeoutSec, got.MaxTimeoutSec)
	}
	if got.MaxPerSession != 3 || !got.StuckKill || got.Drivers["grok"].Command != "grok-custom" {
		t.Fatalf("reloaded other keys: max_per_session=%d stuck_kill=%v cmd=%q", got.MaxPerSession, got.StuckKill, got.Drivers["grok"].Command)
	}
}
