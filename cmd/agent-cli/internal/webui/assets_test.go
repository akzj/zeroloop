package webui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveIndexPathAuto(t *testing.T) {
	path := ResolveIndexPath("")
	if path == "" {
		t.Fatal("expected auto-discovered index.html in this repo")
	}
	if filepath.Base(path) != "index.html" {
		t.Fatalf("base = %q", filepath.Base(path))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("empty index.html")
	}
}

func TestResolveIndexPathExplicit(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "index.html")
	if err := os.WriteFile(file, []byte("<html>ok</html>"), 0600); err != nil {
		t.Fatal(err)
	}
	got := ResolveIndexPath(file)
	if got != file && filepath.Clean(got) != filepath.Clean(file) {
		t.Fatalf("got %q want %q", got, file)
	}
	if ResolveIndexPath(filepath.Join(dir, "missing.html")) != "" {
		t.Fatal("missing explicit path should resolve empty")
	}
}

func TestLoadIndexFallsBackToEmbed(t *testing.T) {
	raw, err := loadIndex("")
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || string(raw) != string(indexHTML) {
		t.Fatalf("embed fallback mismatch: %d bytes", len(raw))
	}
}
