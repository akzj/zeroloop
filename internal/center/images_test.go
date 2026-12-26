package center

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestImageArchiveNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	data := []byte("opaque encrypted fixture")
	id, err := archiveImage(dir, data)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := archiveImage(dir, data); err != nil || got != id {
		t.Fatal("retry failed", err)
	}
	path := filepath.Join(dir, id)
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm()&0077 != 0 {
		t.Fatal("archive permissions", err)
	}
	if err := os.WriteFile(path, []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := archiveImage(dir, data); err == nil {
		t.Fatal("overwrote conflicting object")
	}
	existing, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(existing, []byte("different")) {
		t.Fatal("unexpected replacement")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal("temporary file left behind")
	}
}
