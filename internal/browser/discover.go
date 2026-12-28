package browser

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	DiscoverKindPath = "path"
	DiscoverKindAbs  = "abs"
)

// DiscoveryCandidate is one Chrome/Chromium location DiscoverBinary tries.
type DiscoveryCandidate struct {
	Kind     string `json:"kind"`
	Location string `json:"location"`
}

// DiscoveryHit is one searched candidate plus the path it resolved to, if any.
type DiscoveryHit struct {
	Kind      string `json:"kind"`
	Target    string `json:"target"`
	FoundHere string `json:"found_here"`
}

// Discovery is the Settings/API view of host Chrome/Chromium search.
type Discovery struct {
	Found    bool           `json:"found"`
	Searched []DiscoveryHit `json:"searched"`
}

// DiscoveryCandidates is the ordered Chrome/Chromium search list for goos.
// PATH names, absolute install locations, and Chrome-for-Testing paths all
// come from this function so DiscoverBinary, DiscoverList, the not-found
// error, and GET /api/settings/browser stay in sync.
func DiscoveryCandidates(goos string, env func(string) string) []DiscoveryCandidate {
	if env == nil {
		env = discoveryEnv
	}
	if strings.TrimSpace(goos) == "" {
		goos = runtime.GOOS
	}
	out := []DiscoveryCandidate{
		{Kind: DiscoverKindPath, Location: "google-chrome"},
		{Kind: DiscoverKindPath, Location: "google-chrome-stable"},
		{Kind: DiscoverKindPath, Location: "google-chrome-beta"},
		{Kind: DiscoverKindPath, Location: "chromium"},
		{Kind: DiscoverKindPath, Location: "chromium-browser"},
		{Kind: DiscoverKindAbs, Location: "/opt/google/chrome/chrome"},
		{Kind: DiscoverKindAbs, Location: "/snap/bin/chromium"},
		{Kind: DiscoverKindAbs, Location: "/usr/bin/chromium"},
	}
	switch goos {
	case "darwin":
		out = append(out,
			DiscoveryCandidate{Kind: DiscoverKindAbs, Location: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"},
			DiscoveryCandidate{Kind: DiscoverKindAbs, Location: "/Applications/Chromium.app/Contents/MacOS/Chromium"},
		)
	case "windows":
		for _, root := range []string{env("PROGRAMFILES"), env("PROGRAMFILES(X86)"), env("LOCALAPPDATA")} {
			if strings.TrimSpace(root) == "" {
				continue
			}
			out = append(out,
				DiscoveryCandidate{Kind: DiscoverKindAbs, Location: joinGOOS(goos, root, "Google", "Chrome", "Application", "chrome.exe")},
				DiscoveryCandidate{Kind: DiscoverKindAbs, Location: joinGOOS(goos, root, "Chromium", "Application", "chrome.exe")},
			)
		}
	}
	out = append(out,
		DiscoveryCandidate{Kind: DiscoverKindPath, Location: "chrome-for-testing"},
		DiscoveryCandidate{Kind: DiscoverKindPath, Location: "google-chrome-for-testing"},
		DiscoveryCandidate{Kind: DiscoverKindAbs, Location: "/opt/chrome-for-testing/chrome"},
		DiscoveryCandidate{Kind: DiscoverKindAbs, Location: "/opt/google/chrome-for-testing/chrome"},
	)
	home := strings.TrimSpace(env("HOME"))
	if home == "" {
		home = strings.TrimSpace(env("USERPROFILE"))
	}
	if home != "" {
		out = append(out,
			DiscoveryCandidate{Kind: DiscoverKindAbs, Location: joinGOOS(goos, home, ".cache", "chrome-for-testing", "chrome")},
			DiscoveryCandidate{Kind: DiscoverKindAbs, Location: joinGOOS(goos, home, "chrome-for-testing", "chrome")},
		)
	}
	return out
}

func discoveryEnv(k string) string {
	if k == "HOME" {
		if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
			return h
		}
	}
	return os.Getenv(k)
}

func joinGOOS(goos string, parts ...string) string {
	if goos != "windows" {
		return filepath.Join(parts...)
	}
	var cleaned []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		cleaned = append(cleaned, strings.TrimRight(p, `\/`))
	}
	return strings.Join(cleaned, `\`)
}

func discoveryLookups(lookPath func(string) (string, error), stat func(string) (os.FileInfo, error)) (func(string) (string, error), func(string) (os.FileInfo, error)) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if stat == nil {
		stat = os.Stat
	}
	return lookPath, stat
}

func resolveCandidate(c DiscoveryCandidate, lookPath func(string) (string, error), stat func(string) (os.FileInfo, error)) string {
	switch c.Kind {
	case DiscoverKindPath:
		if found, err := lookPath(c.Location); err == nil && strings.TrimSpace(found) != "" {
			return found
		}
	case DiscoverKindAbs:
		if st, err := stat(c.Location); err == nil && st != nil && !st.IsDir() {
			return c.Location
		}
	}
	return ""
}

func discoveryNotFoundError(cands []DiscoveryCandidate) error {
	tried := make([]string, 0, len(cands))
	for _, c := range cands {
		if loc := strings.TrimSpace(c.Location); loc != "" {
			tried = append(tried, loc)
		}
	}
	return fmt.Errorf("no Chrome/Chromium binary found (tried %s)", strings.Join(tried, ", "))
}

// DiscoverBinary resolves the Chrome/Chromium executable.
// Order: configured path, then DiscoveryCandidates for this GOOS.
func DiscoverBinary(configured string, lookPath func(string) (string, error), stat func(string) (os.FileInfo, error)) (string, error) {
	lookPath, stat = discoveryLookups(lookPath, stat)
	if p := strings.TrimSpace(configured); p != "" {
		if filepath.IsAbs(p) || strings.Contains(p, string(os.PathSeparator)) {
			if st, err := stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
			return "", fmt.Errorf("browser binary not found: %s", p)
		}
		if found, err := lookPath(p); err == nil {
			return found, nil
		}
		return "", fmt.Errorf("browser binary not found: %s", p)
	}
	cands := DiscoveryCandidates(runtime.GOOS, nil)
	for _, c := range cands {
		if found := resolveCandidate(c, lookPath, stat); found != "" {
			return found, nil
		}
	}
	return "", discoveryNotFoundError(cands)
}

// Discover reports every candidate DiscoverBinary would try, and whether any hit.
func Discover(lookPath func(string) (string, error), stat func(string) (os.FileInfo, error)) Discovery {
	lookPath, stat = discoveryLookups(lookPath, stat)
	cands := DiscoveryCandidates(runtime.GOOS, nil)
	out := Discovery{Searched: make([]DiscoveryHit, 0, len(cands))}
	for _, c := range cands {
		hit := DiscoveryHit{Kind: c.Kind, Target: c.Location, FoundHere: resolveCandidate(c, lookPath, stat)}
		if hit.FoundHere != "" {
			out.Found = true
		}
		out.Searched = append(out.Searched, hit)
	}
	return out
}

// DiscoverList returns existing Chrome/Chromium candidates for the Settings picker.
func DiscoverList(lookPath func(string) (string, error), stat func(string) (os.FileInfo, error)) []string {
	lookPath, stat = discoveryLookups(lookPath, stat)
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, c := range DiscoveryCandidates(runtime.GOOS, nil) {
		add(resolveCandidate(c, lookPath, stat))
	}
	return out
}

// ProbeVersion runs `<binary> --version`.
func ProbeVersion(binary string) string {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binary, "--version").CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(out))
	}
	return strings.TrimSpace(string(out))
}

// LaunchArgs builds the managed Chrome argv. Never includes --enable-automation
// or a user-agent override.
func LaunchArgs(userDataDir, profileDir string, port int, headless bool) []string {
	if strings.TrimSpace(profileDir) == "" {
		profileDir = "Default"
	}
	args := []string{
		"--user-data-dir=" + userDataDir,
		"--profile-directory=" + profileDir,
		"--remote-debugging-address=127.0.0.1",
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--no-first-run",
		"--no-default-browser-check",
	}
	if headless {
		args = append(args, "--headless=new")
	}
	return args
}
