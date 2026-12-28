package browser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultProfileRoundTrip(t *testing.T) {
	mem := t.TempDir()
	path := filepath.Join(mem, "browser.json")
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.DefaultProfile = "daily-default"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultProfile != "daily-default" {
		t.Fatalf("default_profile %q", got.DefaultProfile)
	}

	mgr := NewManager(mem, got)
	mgr.SetConfigPath(path)
	if err := mgr.SetDefaultProfile("marble"); err != nil {
		t.Fatal(err)
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(disk), `"default_profile": "marble"`) {
		t.Fatalf("browser.json not updated: %s", disk)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.DefaultProfile != "marble" {
		t.Fatalf("reloaded %q", reloaded.DefaultProfile)
	}
}

func TestDefaultProfileRejectsUnknownName(t *testing.T) {
	mem := t.TempDir()
	path := filepath.Join(mem, "browser.json")
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.DefaultProfile = "no-such-profile"
	if err := Save(path, cfg); err == nil || !strings.Contains(err.Error(), "unknown default_profile") {
		t.Fatalf("Save should reject unknown default_profile, got %v", err)
	}

	cfg.DefaultProfile = "marble"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(mem, cfg)
	mgr.SetConfigPath(path)
	if err := mgr.SetDefaultProfile("ghost"); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("SetDefaultProfile should reject unknown name, got %v", err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultProfile != "marble" {
		t.Fatalf("unknown name must not persist, got %q", got.DefaultProfile)
	}
}
