package browser

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// LockInfo is the on-disk holder record for one resolved user-data-dir.
type LockInfo struct {
	Holder   string `json:"holder"`
	PID      int    `json:"pid"`
	Endpoint string `json:"endpoint"`
	Profile  string `json:"profile"`
	Dir      string `json:"user_data_dir"`
	TakenAt  string `json:"taken_at"`
}

func lockDir(memoryRoot string) string {
	return filepath.Join(memoryRoot, "browser", "locks")
}

func lockPath(memoryRoot, userDataDir string) string {
	sum := sha256.Sum256([]byte(resolvePath(userDataDir)))
	return filepath.Join(lockDir(memoryRoot), hex.EncodeToString(sum[:16])+".lock")
}

func readLock(path string) (LockInfo, error) {
	var info LockInfo
	b, err := os.ReadFile(path)
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(b, &info); err != nil {
		return info, err
	}
	return info, nil
}

func writeLock(path string, info LockInfo) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil
}

// ErrProfileBusy is returned when another live holder owns the profile and CDP
// is not attachable.
type ErrProfileBusy struct {
	Holder   string
	Endpoint string
	Profile  string
}

func (e ErrProfileBusy) Error() string {
	holder := e.Holder
	if holder == "" {
		holder = "unknown"
	}
	return fmt.Sprintf("profile_busy: holder=%s profile=%s endpoint=%s", holder, e.Profile, e.Endpoint)
}

// acquireLock tries to become the holder for userDataDir.
// If another live holder exists, returns the existing LockInfo and held=true
// without taking the lock (caller should attach or return profile_busy).
func acquireLock(memoryRoot, userDataDir, holder, profile, endpoint string) (info LockInfo, heldByOther bool, err error) {
	if err := os.MkdirAll(lockDir(memoryRoot), 0o700); err != nil {
		return LockInfo{}, false, err
	}
	path := lockPath(memoryRoot, userDataDir)
	existing, readErr := readLock(path)
	if readErr == nil && existing.PID != 0 {
		sameHolder := existing.Holder == holder && existing.PID == os.Getpid()
		if !sameHolder && pidAlive(existing.PID) {
			return existing, true, nil
		}
	}
	info = LockInfo{
		Holder:   holder,
		PID:      os.Getpid(),
		Endpoint: endpoint,
		Profile:  profile,
		Dir:      resolvePath(userDataDir),
		TakenAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeLock(path, info); err != nil {
		return LockInfo{}, false, err
	}
	return info, false, nil
}

func updateLockEndpoint(memoryRoot, userDataDir, endpoint string) {
	path := lockPath(memoryRoot, userDataDir)
	info, err := readLock(path)
	if err != nil {
		return
	}
	info.Endpoint = endpoint
	_ = writeLock(path, info)
}

func releaseLock(memoryRoot, userDataDir, holder string) {
	path := lockPath(memoryRoot, userDataDir)
	info, err := readLock(path)
	if err != nil {
		return
	}
	if info.Holder != "" && holder != "" && info.Holder != holder && info.PID != os.Getpid() {
		return
	}
	_ = os.Remove(path)
}

func busyError(info LockInfo) error {
	return ErrProfileBusy{Holder: info.Holder, Endpoint: info.Endpoint, Profile: info.Profile}
}

func lockHolderLabel(sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Sprintf("pid:%d", os.Getpid())
	}
	return sessionID
}
