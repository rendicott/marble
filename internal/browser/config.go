package browser

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	ModeLaunch = "launch"
	ModeAttach = "attach"

	KindManaged = "managed"
	KindSystem  = "system"

	SigninHumanHandoff = "human_handoff"

	DefaultProfileName = "marble"
)

// Profile is one named Chrome user-data target in browser.json.
type Profile struct {
	Kind             string `json:"kind"`
	UserDataDir      string `json:"user_data_dir"`
	ProfileDirectory string `json:"profile_directory"`
	Label            string `json:"label"`
}

// Config is $MEMORY/browser.json (ADR-0044).
type Config struct {
	Enabled        bool               `json:"enabled"`
	Binary         string             `json:"binary"`
	Mode           string             `json:"mode"`
	Headless       bool               `json:"headless"`
	CDPBind        string             `json:"cdp_bind"`
	CDPPort        int                `json:"cdp_port"`
	AttachEndpoint string             `json:"attach_endpoint"`
	DefaultProfile string             `json:"default_profile"`
	SigninPolicy   string             `json:"signin_policy"`
	AllowedOrigins []string           `json:"allowed_origins"`
	Profiles       map[string]Profile `json:"profiles"`
}

// DefaultConfig is off — missing browser.json means tools stay hidden.
func DefaultConfig() Config {
	return Config{
		Enabled:        false,
		Binary:         "",
		Mode:           ModeLaunch,
		Headless:       false,
		CDPBind:        "127.0.0.1",
		CDPPort:        0,
		AttachEndpoint: "",
		DefaultProfile: DefaultProfileName,
		SigninPolicy:   SigninHumanHandoff,
		AllowedOrigins: []string{},
		Profiles: map[string]Profile{
			DefaultProfileName: {
				Kind:             KindManaged,
				UserDataDir:      "",
				ProfileDirectory: "Default",
				Label:            "Marble default",
			},
			"daily-default": {
				Kind:             KindSystem,
				UserDataDir:      "",
				ProfileDirectory: "Default",
				Label:            "Daily Chrome Default (attach-only on Chrome 136+)",
			},
			"daily-p1": {
				Kind:             KindSystem,
				UserDataDir:      "",
				ProfileDirectory: "Profile 1",
				Label:            "Daily Chrome Profile 1 (attach-only on Chrome 136+)",
			},
		},
	}
}

// ResolveConfigPath picks --browser-config or $MEMORY/browser.json.
func ResolveConfigPath(explicit, memoryRoot string) string {
	if strings.TrimSpace(explicit) != "" {
		abs, err := filepath.Abs(explicit)
		if err == nil {
			return abs
		}
		return explicit
	}
	if memoryRoot == "" {
		return ""
	}
	return filepath.Join(memoryRoot, "browser.json")
}

// Load reads a browser config file. Missing file → DefaultConfig (disabled).
func Load(path string) (Config, error) {
	cfg := DefaultConfig()
	path = strings.TrimSpace(path)
	if path == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return DefaultConfig(), fmt.Errorf("browser config: %w", err)
	}
	cfg = applyDefaults(cfg)
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func applyDefaults(c Config) Config {
	d := DefaultConfig()
	c.Mode = strings.ToLower(strings.TrimSpace(c.Mode))
	if c.Mode == "" {
		c.Mode = d.Mode
	}
	c.CDPBind = strings.TrimSpace(c.CDPBind)
	if c.CDPBind == "" {
		c.CDPBind = d.CDPBind
	}
	c.DefaultProfile = strings.TrimSpace(c.DefaultProfile)
	if c.DefaultProfile == "" {
		c.DefaultProfile = d.DefaultProfile
	}
	c.SigninPolicy = strings.ToLower(strings.TrimSpace(c.SigninPolicy))
	if c.SigninPolicy == "" {
		c.SigninPolicy = d.SigninPolicy
	}
	if c.AllowedOrigins == nil {
		c.AllowedOrigins = []string{}
	}
	if c.Profiles == nil {
		c.Profiles = d.Profiles
	}
	if _, ok := c.Profiles[c.DefaultProfile]; !ok && len(c.Profiles) == 0 {
		c.Profiles = d.Profiles
	}
	for name, p := range c.Profiles {
		p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
		if p.Kind == "" {
			p.Kind = KindManaged
		}
		if strings.TrimSpace(p.ProfileDirectory) == "" {
			p.ProfileDirectory = "Default"
		}
		c.Profiles[name] = p
	}
	return c
}

// ApplyDisable forces enabled=false when --browser-disable is set.
func ApplyDisable(cfg Config, disable bool) Config {
	if disable {
		cfg.Enabled = false
	}
	return cfg
}

// Validate checks mode, bind, and sign-in policy.
func (c Config) Validate() error {
	switch c.Mode {
	case ModeLaunch, ModeAttach:
	default:
		return fmt.Errorf("browser: unknown mode %q", c.Mode)
	}
	if c.SigninPolicy != SigninHumanHandoff {
		return fmt.Errorf("browser: signin_policy must be %q in v1", SigninHumanHandoff)
	}
	if err := checkLoopbackBind(c.CDPBind); err != nil {
		return err
	}
	if c.CDPPort < 0 || c.CDPPort > 65535 {
		return fmt.Errorf("browser: cdp_port out of range")
	}
	if strings.TrimSpace(c.AttachEndpoint) != "" {
		if err := checkLoopbackEndpoint(c.AttachEndpoint); err != nil {
			return err
		}
	}
	name := strings.TrimSpace(c.DefaultProfile)
	if name == "" {
		return fmt.Errorf("browser: default_profile is required")
	}
	if _, ok := c.Profiles[name]; !ok {
		return fmt.Errorf("browser: unknown default_profile %q", name)
	}
	return nil
}

// SetDefaultProfile updates default_profile after checking the name is configured.
func (m *Manager) SetDefaultProfile(name string) error {
	if m == nil {
		return fmt.Errorf("browser unavailable")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("default_profile is required")
	}
	cfg := m.ConfigSnapshot()
	if _, ok := cfg.Profiles[name]; !ok {
		return fmt.Errorf("unknown browser profile %q", name)
	}
	cfg.DefaultProfile = name
	return m.ApplyConfig(cfg, true)
}

// Save writes cfg to path (mode 0600). Creates parent dir if needed.
func Save(path string, cfg Config) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("browser config path empty")
	}
	cfg = applyDefaults(cfg)
	if err := cfg.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
