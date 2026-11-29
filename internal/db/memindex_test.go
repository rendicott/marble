package db

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFTS5Available fails loudly if the SQLite driver was built without FTS5,
// bm25(), snippet() or phrase MATCH. memory_search depends on all four.
func TestFTS5Available(t *testing.T) {
	s, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "fts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Exec(`CREATE VIRTUAL TABLE ft USING fts5(path UNINDEXED, body)`); err != nil {
		t.Fatalf("FTS5 unavailable in modernc.org/sqlite: %v", err)
	}
	for _, row := range [][2]string{
		{"a.md", "azure trusted signing for the windows build"},
		{"b.md", "windows windows windows update"},
	} {
		if _, err := s.Exec(`INSERT INTO ft(path, body) VALUES (?, ?)`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	var path, snip string
	var score float64
	err = s.QueryRow(`SELECT path, bm25(ft, 0.0, 1.0) AS score, snippet(ft, 1, '[', ']', '…', 8)
		FROM ft WHERE ft MATCH ? ORDER BY score ASC LIMIT 1`, `"trusted signing"`).Scan(&path, &score, &snip)
	if err != nil {
		t.Fatalf("bm25/snippet/phrase MATCH: %v", err)
	}
	if path != "a.md" || score >= 0 || snip == "" {
		t.Fatalf("path=%s score=%v snippet=%q (bm25 must be negative)", path, score, snip)
	}
}

func TestOpenMemIndexCreatesSchema(t *testing.T) {
	root := t.TempDir()
	s, err := OpenMemIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	ver, err := memIndexVersion(s)
	if err != nil || ver != MemIndexSchemaVersion {
		t.Fatalf("version %d err %v", ver, err)
	}
	var mode string
	if err := s.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode %q %v", mode, err)
	}
	for _, name := range []string{"mem_doc", "mem_fts", "mem_doc_ai", "mem_doc_ad", "mem_doc_au", "mem_doc_kind"} {
		var n int
		if err := s.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d %v", name, n, err)
		}
	}
	s.Close()
	if _, err := os.Stat(filepath.Join(root, MemIndexFile)); err != nil {
		t.Fatal(err)
	}
	// Reopen is idempotent.
	s2, err := OpenMemIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
}

// TestMemIndexV1UpgradesToPorter builds a schema-v1 index the way v0.4.38
// did (unicode61, no porter), inserts one document containing only "signed",
// then opens it with this binary. The upgrade must re-stem that row so
// "signing" matches, without rereading markdown.
func TestMemIndexV1UpgradesToPorter(t *testing.T) {
	root := t.TempDir()
	s, err := sql.Open("sqlite", filepath.Join(root, MemIndexFile))
	if err != nil {
		t.Fatal(err)
	}
	legacy := []string{
		`CREATE TABLE mem_index_meta (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			schema_version INTEGER NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			last_reindexed_at TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO mem_index_meta (id, schema_version, created_at, updated_at) VALUES (1, 1, 't', 't')`,
		`CREATE TABLE mem_doc (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			path TEXT NOT NULL UNIQUE,
			kind TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			headings TEXT NOT NULL DEFAULT '',
			body TEXT NOT NULL DEFAULT '',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			mtime_unix INTEGER NOT NULL DEFAULT 0,
			content_hash TEXT NOT NULL DEFAULT '',
			indexed_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE VIRTUAL TABLE mem_fts USING fts5(
			path UNINDEXED, title, headings, body,
			content='mem_doc', content_rowid='id',
			tokenize='unicode61 remove_diacritics 2'
		)`,
		`CREATE TRIGGER mem_doc_ai AFTER INSERT ON mem_doc BEGIN
			INSERT INTO mem_fts(rowid, path, title, headings, body)
			VALUES (new.id, new.path, new.title, new.headings, new.body);
		END`,
	}
	for _, q := range legacy {
		if _, err := s.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Exec(`INSERT INTO mem_doc(path, kind, title, body) VALUES ('knowledge/only.md', 'knowledge', 'only', 'signed')`); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := s.QueryRow(`SELECT count(*) FROM mem_fts WHERE mem_fts MATCH ?`, `"signing"`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != 0 {
		t.Fatal("legacy tokenizer already stemmed; the fixture does not prove the upgrade")
	}
	s.Close()

	s2, err := OpenMemIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	ver, err := memIndexVersion(s2)
	if err != nil || ver != 2 {
		t.Fatalf("version %d err %v", ver, err)
	}
	var ddl string
	if err := s2.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'mem_fts'`).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ddl, "porter unicode61 remove_diacritics 2") {
		t.Fatalf("tokenizer: %s", ddl)
	}
	var n int
	if err := s2.QueryRow(`SELECT count(*) FROM mem_fts WHERE mem_fts MATCH ?`, `"signing"`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("signing matches after upgrade: %d", n)
	}
}

func TestOpenMemIndexRefusesNewerSchema(t *testing.T) {
	root := t.TempDir()
	s, err := OpenMemIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Exec(`UPDATE mem_index_meta SET schema_version = 99`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := OpenMemIndex(root); err == nil {
		t.Fatal("expected newer-schema error")
	}
}

func TestMemIndexTriggersKeepFTSInStep(t *testing.T) {
	s, err := OpenMemIndex(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	count := func(expr string) int {
		var n int
		if err := s.QueryRow(`SELECT COUNT(*) FROM mem_fts WHERE mem_fts MATCH ?`, expr).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := s.Exec(`INSERT INTO mem_doc(path, kind, body) VALUES ('knowledge/a.md', 'knowledge', 'alpha')`); err != nil {
		t.Fatal(err)
	}
	if count("alpha") != 1 {
		t.Fatal("insert not indexed")
	}
	if _, err := s.Exec(`UPDATE mem_doc SET body = 'beta' WHERE path = 'knowledge/a.md'`); err != nil {
		t.Fatal(err)
	}
	if count("alpha") != 0 || count("beta") != 1 {
		t.Fatal("update not re-indexed")
	}
	if _, err := s.Exec(`DELETE FROM mem_doc`); err != nil {
		t.Fatal(err)
	}
	if count("beta") != 0 {
		t.Fatal("delete not removed from index")
	}
	if _, err := s.Exec(`INSERT INTO mem_fts(mem_fts) VALUES('rebuild')`); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
}
