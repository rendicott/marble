package browser

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type diskFakeFileInfo struct {
	name string
	dir  bool
}

func (f diskFakeFileInfo) Name() string       { return f.name }
func (f diskFakeFileInfo) Size() int64        { return 0 }
func (f diskFakeFileInfo) Mode() os.FileMode  { return 0 }
func (f diskFakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f diskFakeFileInfo) IsDir() bool        { return f.dir }
func (f diskFakeFileInfo) Sys() interface{}   { return nil }

type fakeFS struct {
	dirs  map[string]bool
	files map[string][]byte
}

func (fs *fakeFS) Stat(path string) (os.FileInfo, error) {
	path = filepath.Clean(path)
	if fs.dirs[path] {
		return diskFakeFileInfo{name: filepath.Base(path), dir: true}, nil
	}
	if _, ok := fs.files[path]; ok {
		return diskFakeFileInfo{name: filepath.Base(path), dir: false}, nil
	}
	return nil, os.ErrNotExist
}

func (fs *fakeFS) ReadFile(path string) ([]byte, error) {
	path = filepath.Clean(path)
	b, ok := fs.files[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}

func TestInspectProfilesManagedExistsAndEmails(t *testing.T) {
	mem := "/mem"
	dir := ManagedProfileDir(mem, "marble")
	prof := filepath.Join(dir, "Default")
	prefs := filepath.Join(prof, "Preferences")
	fs := &fakeFS{
		dirs: map[string]bool{
			filepath.Clean(dir):  true,
			filepath.Clean(prof): true,
		},
		files: map[string][]byte{
			filepath.Clean(prefs): []byte(`{
				"account_info": [
					{"email": "one@example.com", "full_name": "One"},
					{"email": " two@example.com "},
					{"email": "one@example.com"}
				],
				"google": {"services": {"signin": "SECRET"}},
				"profile": {"password_manager": true}
			}`),
			filepath.Clean(filepath.Join(prof, "Cookies")): []byte("SECRETCOOKIEVALUE"),
		},
	}
	cfg := DefaultConfig()
	got := InspectProfiles(cfg, mem, "linux", "/home/op", "", fs.Stat, fs.ReadFile)
	st := got["marble"]
	if !st.Exists {
		t.Fatalf("marble should exist: %+v", st)
	}
	if !st.CDPCapable {
		t.Fatal("managed profile must be CDP-capable")
	}
	if len(st.SignedInAccounts) != 2 || st.SignedInAccounts[0] != "one@example.com" || st.SignedInAccounts[1] != "two@example.com" {
		t.Fatalf("accounts %+v", st.SignedInAccounts)
	}
	blob, _ := json.Marshal(st)
	if strings.Contains(string(blob), "SECRET") || strings.Contains(string(blob), "COOKIE") {
		t.Fatalf("secret leaked: %s", blob)
	}
}

func TestInspectProfilesMissingDirIsNotFound(t *testing.T) {
	fs := &fakeFS{dirs: map[string]bool{}, files: map[string][]byte{}}
	cfg := DefaultConfig()
	got := InspectProfiles(cfg, "/mem", "linux", "/home/op", "", fs.Stat, fs.ReadFile)
	st := got["marble"]
	if st.Exists {
		t.Fatalf("missing dir must not exist: %+v", st)
	}
	if !st.CDPCapable {
		t.Fatal("managed remains CDP-capable even when the dir is missing")
	}
	if st.SignedInAccounts != nil {
		t.Fatalf("accounts should be omitted: %+v", st.SignedInAccounts)
	}
}

func TestInspectProfilesSystemCDPOnlyWithAttach(t *testing.T) {
	home := "/home/op"
	userData := filepath.Join(home, ".config", "google-chrome")
	prof := filepath.Join(userData, "Default")
	fs := &fakeFS{
		dirs: map[string]bool{
			filepath.Clean(userData): true,
			filepath.Clean(prof):     true,
		},
		files: map[string][]byte{
			filepath.Clean(filepath.Join(prof, "Preferences")): []byte(`{"account_info":[{"email":"daily@example.com"}]}`),
		},
	}
	cfg := DefaultConfig()
	got := InspectProfiles(cfg, "/mem", "linux", home, "", fs.Stat, fs.ReadFile)
	st := got["daily-default"]
	if !st.Exists {
		t.Fatalf("system profile should exist: %+v", st)
	}
	if st.CDPCapable {
		t.Fatal("system profile without attach_endpoint must not be CDP-capable")
	}
	if len(st.SignedInAccounts) != 1 || st.SignedInAccounts[0] != "daily@example.com" {
		t.Fatalf("accounts %+v", st.SignedInAccounts)
	}

	cfg.AttachEndpoint = "http://127.0.0.1:9222"
	got = InspectProfiles(cfg, "/mem", "linux", home, "", fs.Stat, fs.ReadFile)
	if !got["daily-default"].CDPCapable {
		t.Fatal("system profile with attach_endpoint must be CDP-capable")
	}
}

func TestInspectProfilesOmitsAccountsOnPreferencesError(t *testing.T) {
	mem := "/mem"
	dir := ManagedProfileDir(mem, "marble")
	prof := filepath.Join(dir, "Default")
	fs := &fakeFS{
		dirs: map[string]bool{
			filepath.Clean(dir):  true,
			filepath.Clean(prof): true,
		},
		files: map[string][]byte{
			filepath.Clean(filepath.Join(prof, "Preferences")): []byte(`{not json`),
		},
	}
	cfg := DefaultConfig()
	got := InspectProfiles(cfg, mem, "linux", "/home/op", "", fs.Stat, fs.ReadFile)
	st := got["marble"]
	if !st.Exists {
		t.Fatal("dir exists even if Preferences is invalid")
	}
	if st.SignedInAccounts != nil {
		t.Fatalf("invalid Preferences must omit accounts: %+v", st.SignedInAccounts)
	}
}

func TestInspectProfilesRejectsTraversalProfileDirectory(t *testing.T) {
	fs := &fakeFS{dirs: map[string]bool{}, files: map[string][]byte{}}
	cfg := DefaultConfig()
	p := cfg.Profiles["marble"]
	p.ProfileDirectory = "../Cookies"
	cfg.Profiles["marble"] = p
	got := InspectProfiles(cfg, "/mem", "linux", "/home/op", "", fs.Stat, fs.ReadFile)
	if got["marble"].Exists {
		t.Fatal("traversal profile_directory must not count as exists")
	}
}
