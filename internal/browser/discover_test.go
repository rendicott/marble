package browser

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDiscoveryCandidatesDriveErrorMessage(t *testing.T) {
	env := func(k string) string {
		if k == "HOME" {
			return "/home/op"
		}
		return ""
	}
	cands := DiscoveryCandidates("linux", env)
	if len(cands) < 2 {
		t.Fatalf("expected several candidates, got %d", len(cands))
	}
	var pathN, absN int
	locs := make([]string, 0, len(cands))
	for _, c := range cands {
		if c.Kind != DiscoverKindPath && c.Kind != DiscoverKindAbs {
			t.Fatalf("unexpected kind %q for %q", c.Kind, c.Location)
		}
		if strings.TrimSpace(c.Location) == "" {
			t.Fatal("empty candidate location")
		}
		locs = append(locs, c.Location)
		if c.Kind == DiscoverKindPath {
			pathN++
		} else {
			absN++
		}
	}
	if pathN < 2 || absN < 2 {
		t.Fatalf("need path and abs candidates, path=%d abs=%d", pathN, absN)
	}

	lookPath := func(string) (string, error) { return "", fmt.Errorf("not found") }
	stat := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	_, err := DiscoverBinary("", lookPath, stat)
	if err == nil {
		t.Fatal("expected not-found error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "no Chrome/Chromium binary found") {
		t.Fatalf("error %q", msg)
	}
	hits := 0
	for _, loc := range locs {
		if strings.Contains(msg, loc) {
			hits++
		}
	}
	if hits < 2 {
		t.Fatalf("error text must contain at least two candidate locations, got %d in %q", hits, msg)
	}
	if runtime.GOOS == "linux" {
		if !strings.Contains(msg, "google-chrome") || !strings.Contains(msg, "/opt/google/chrome/chrome") {
			t.Fatalf("linux error should name PATH and abs candidates: %q", msg)
		}
	}

	rep := Discover(lookPath, stat)
	if rep.Found {
		t.Fatal("empty fakes must report found=false")
	}
	if len(rep.Searched) != len(DiscoveryCandidates(runtime.GOOS, nil)) {
		t.Fatalf("searched %d candidates, DiscoveryCandidates %d", len(rep.Searched), len(DiscoveryCandidates(runtime.GOOS, nil)))
	}
	for i, hit := range rep.Searched {
		want := DiscoveryCandidates(runtime.GOOS, nil)[i]
		if hit.Kind != want.Kind || hit.Target != want.Location {
			t.Fatalf("searched[%d]=%+v want kind=%s target=%s", i, hit, want.Kind, want.Location)
		}
		if hit.FoundHere != "" {
			t.Fatalf("empty fakes found %q at %s", hit.FoundHere, hit.Target)
		}
	}
}

func TestDiscoverListUsesCandidates(t *testing.T) {
	lookPath := func(name string) (string, error) {
		if name == "google-chrome" {
			return "/usr/bin/google-chrome", nil
		}
		return "", fmt.Errorf("not found")
	}
	stat := func(p string) (os.FileInfo, error) {
		if p == "/opt/google/chrome/chrome" {
			return fakeFileInfo{}, nil
		}
		return nil, os.ErrNotExist
	}
	got := DiscoverList(lookPath, stat)
	if len(got) != 2 || got[0] != "/usr/bin/google-chrome" || got[1] != "/opt/google/chrome/chrome" {
		t.Fatalf("DiscoverList %v", got)
	}
	bin, err := DiscoverBinary("", lookPath, stat)
	if err != nil || bin != "/usr/bin/google-chrome" {
		t.Fatalf("DiscoverBinary %q %v", bin, err)
	}
	rep := Discover(lookPath, stat)
	if !rep.Found {
		t.Fatal("expected found=true")
	}
}

type fakeFileInfo struct{}

func (fakeFileInfo) Name() string       { return "chrome" }
func (fakeFileInfo) Size() int64        { return 1 }
func (fakeFileInfo) Mode() os.FileMode  { return 0o755 }
func (fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (fakeFileInfo) IsDir() bool        { return false }
func (fakeFileInfo) Sys() any           { return nil }
