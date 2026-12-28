package browser

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoginDataPeanutsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Login Data")
	secret := "s3cret-peanuts-value"
	if err := upsertVaultLogin(path, legacyPeanuts, "https://example.com/login", "ada", secret); err != nil {
		t.Fatal(err)
	}
	entries, err := listVaultEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Username != "ada" {
		t.Fatalf("entries %+v", entries)
	}
	if entries[0].Origin == "" {
		t.Fatal("origin missing")
	}
	got, err := lookupVaultSecret(path, legacyPeanuts, "https://example.com", "ada")
	if err != nil {
		t.Fatal(err)
	}
	if got.password != secret {
		t.Fatalf("decrypt mismatch")
	}
	if got.Username != "ada" {
		t.Fatalf("username %q", got.Username)
	}

	blob, err := encryptLoginPassword(secret, legacyPeanuts)
	if err != nil {
		t.Fatal(err)
	}
	if len(blob) < 3 || string(blob[:3]) != "v10" {
		t.Fatalf("missing v10 prefix: %q", blob[:min(3, len(blob))])
	}
	plain, err := decryptLoginPassword(blob, legacyPeanuts)
	if err != nil {
		t.Fatal(err)
	}
	if plain != secret {
		t.Fatal("round trip decrypt failed")
	}

	if err := upsertVaultLogin(path, legacyPeanuts, "example.com", "ada", "rotated"); err != nil {
		t.Fatal(err)
	}
	got, err = lookupVaultSecret(path, legacyPeanuts, "https://example.com/", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.password != "rotated" {
		t.Fatal("upsert did not replace password")
	}
}

func TestCopyLoginDataTemp(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Login Data")
	if err := os.WriteFile(src, []byte("sqlite-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src+"-wal", []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst, cleanup, err := copyLoginDataTemp(src)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "sqlite-bytes" {
		t.Fatalf("copy %q", b)
	}
	wal, err := os.ReadFile(dst + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if string(wal) != "wal" {
		t.Fatalf("wal copy %q", wal)
	}
}

func TestPublicSuffixOrigin(t *testing.T) {
	for _, o := range []string{"com", "https://com", "co.uk", "https://co.uk"} {
		if !IsPublicSuffixOrigin(o) {
			t.Errorf("%q should be a public suffix", o)
		}
	}
	if IsPublicSuffixOrigin("https://example.com") {
		t.Fatal("example.com is registrable")
	}
}
