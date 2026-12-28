package browser

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// DefaultUserDataDirs returns the platform default Chrome/Chromium User Data
// directories. Launch+CDP against any of these is refused (Chrome 136+).
func DefaultUserDataDirs(goos, home, localAppData string) []string {
	home = strings.TrimSpace(home)
	switch goos {
	case "darwin":
		return []string{
			filepath.Join(home, "Library", "Application Support", "Google", "Chrome"),
			filepath.Join(home, "Library", "Application Support", "Chromium"),
		}
	case "windows":
		local := strings.TrimSpace(localAppData)
		if local == "" {
			local = filepath.Join(home, "AppData", "Local")
		}
		return []string{
			filepath.Join(local, "Google", "Chrome", "User Data"),
			filepath.Join(local, "Chromium", "User Data"),
		}
	default:
		return []string{
			filepath.Join(home, ".config", "google-chrome"),
			filepath.Join(home, ".config", "chromium"),
			filepath.Join(home, "snap", "chromium", "common", "chromium"),
		}
	}
}

func currentHome() string {
	h, _ := os.UserHomeDir()
	return h
}

func currentLocalAppData() string {
	return os.Getenv("LOCALAPPDATA")
}

// resolvePath cleans, absolutizes, and EvalSymlinks when the path exists.
func resolvePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// IsDefaultUserDataDir reports whether resolved is a platform default User Data dir.
func IsDefaultUserDataDir(resolved, goos, home, localAppData string) bool {
	got := resolvePath(resolved)
	if got == "" {
		return false
	}
	for _, cand := range DefaultUserDataDirs(goos, home, localAppData) {
		if resolvePath(cand) == got {
			return true
		}
	}
	return false
}

// DefaultDirLaunchError is the refusal returned when launch+CDP would target a
// Chrome 136+ default user-data directory.
func DefaultDirLaunchError(dir string) error {
	return fmt.Errorf("refusing to launch Chrome with CDP on the default user-data directory %s (Chrome 136+ ignores --remote-debugging-port there). Use a Marble-managed profile under $MEMORY/browser/profiles/<name>, or attach-only to an already-running Chrome (mode=attach with a loopback attach_endpoint)", dir)
}

// ManagedProfileDir is $MEMORY/browser/profiles/<name>.
func ManagedProfileDir(memoryRoot, name string) string {
	return filepath.Join(memoryRoot, "browser", "profiles", name)
}

// ResolveUserDataDir returns the absolute user-data-dir for a profile.
func ResolveUserDataDir(memoryRoot, name string, p Profile, goos, home, localAppData string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("profile name is required")
	}
	kind := strings.ToLower(strings.TrimSpace(p.Kind))
	if kind == "" {
		kind = KindManaged
	}
	custom := strings.TrimSpace(p.UserDataDir)
	switch kind {
	case KindManaged:
		if custom == "" {
			if memoryRoot == "" {
				return "", fmt.Errorf("memory root not configured")
			}
			return resolvePath(ManagedProfileDir(memoryRoot, name)), nil
		}
		return resolvePath(custom), nil
	case KindSystem:
		if custom != "" {
			return resolvePath(custom), nil
		}
		dirs := DefaultUserDataDirs(goos, home, localAppData)
		if len(dirs) == 0 {
			return "", fmt.Errorf("no default Chrome user-data dir for %s", goos)
		}
		return resolvePath(dirs[0]), nil
	default:
		return "", fmt.Errorf("unknown profile kind %q", p.Kind)
	}
}

func ensureManagedDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// validProfileName rejects empty names and path separators / traversal.
func validProfileName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid profile name %q", name)
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid profile name %q", name)
	}
	if filepath.Base(name) != name {
		return fmt.Errorf("invalid profile name %q", name)
	}
	return nil
}

// managedProfilesRoot is $MEMORY/browser/profiles.
func managedProfilesRoot(memoryRoot string) string {
	return filepath.Join(memoryRoot, "browser", "profiles")
}

// containedIn reports whether resolved dir is strictly inside root.
func containedIn(root, dir string) bool {
	root = resolvePath(root)
	dir = resolvePath(dir)
	if root == "" || dir == "" {
		return false
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return true
}

func runtimeGOOS() string { return runtime.GOOS }
