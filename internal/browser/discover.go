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

// DiscoverBinary resolves the Chrome/Chromium executable.
// Order: configured path; google-chrome; google-chrome-stable; google-chrome-beta;
// chromium; chromium-browser; /opt/google/chrome/chrome; snap chromium; Chrome for Testing.
func DiscoverBinary(configured string, lookPath func(string) (string, error), stat func(string) (os.FileInfo, error)) (string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if stat == nil {
		stat = os.Stat
	}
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
	names := []string{
		"google-chrome",
		"google-chrome-stable",
		"google-chrome-beta",
		"chromium",
		"chromium-browser",
	}
	for _, n := range names {
		if found, err := lookPath(n); err == nil {
			return found, nil
		}
	}
	absCandidates := []string{
		"/opt/google/chrome/chrome",
		"/snap/bin/chromium",
		"/usr/bin/chromium",
	}
	if runtime.GOOS == "darwin" {
		absCandidates = append(absCandidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		)
	}
	if runtime.GOOS == "windows" {
		local := os.Getenv("LOCALAPPDATA")
		pf := os.Getenv("PROGRAMFILES")
		pf86 := os.Getenv("PROGRAMFILES(X86)")
		for _, root := range []string{pf, pf86, local} {
			if root == "" {
				continue
			}
			absCandidates = append(absCandidates,
				filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(root, "Chromium", "Application", "chrome.exe"),
			)
		}
	}
	for _, c := range absCandidates {
		if st, err := stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	for _, n := range []string{"chrome-for-testing", "google-chrome-for-testing"} {
		if found, err := lookPath(n); err == nil {
			return found, nil
		}
	}
	cft := chromeForTestingCandidates()
	for _, c := range cft {
		if st, err := stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return "", fmt.Errorf("no Chrome/Chromium binary found (tried google-chrome, google-chrome-stable, chromium, chromium-browser, /opt/google/chrome/chrome, Chrome for Testing)")
}

// DiscoverList returns existing Chrome/Chromium candidates for the Settings picker.
func DiscoverList(lookPath func(string) (string, error), stat func(string) (os.FileInfo, error)) []string {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if stat == nil {
		stat = os.Stat
	}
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
	for _, n := range []string{"google-chrome", "google-chrome-stable", "google-chrome-beta", "chromium", "chromium-browser", "chrome-for-testing", "google-chrome-for-testing"} {
		if found, err := lookPath(n); err == nil {
			add(found)
		}
	}
	absCandidates := []string{
		"/opt/google/chrome/chrome",
		"/snap/bin/chromium",
		"/usr/bin/chromium",
	}
	if runtime.GOOS == "darwin" {
		absCandidates = append(absCandidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		)
	}
	for _, c := range absCandidates {
		if st, err := stat(c); err == nil && !st.IsDir() {
			add(c)
		}
	}
	for _, c := range chromeForTestingCandidates() {
		if st, err := stat(c); err == nil && !st.IsDir() {
			add(c)
		}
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

func chromeForTestingCandidates() []string {
	home, _ := os.UserHomeDir()
	var out []string
	out = append(out,
		"/opt/chrome-for-testing/chrome",
		"/opt/google/chrome-for-testing/chrome",
	)
	if home != "" {
		out = append(out,
			filepath.Join(home, ".cache", "chrome-for-testing", "chrome"),
			filepath.Join(home, "chrome-for-testing", "chrome"),
		)
	}
	return out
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
