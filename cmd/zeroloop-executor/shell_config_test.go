package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestShellStartupNeedsNoRegistry(t *testing.T) {
	var log bytes.Buffer
	// Reach working-directory validation without contacting a server.
	args := []string{"-url", "https://center.fixture", "-cert", "cert", "-key", "key", "-ca", "ca", "-binding-root", "root", "-hpke-key", "hpke", "-worker-trust", "trust", "-outbox", "outbox", "-shell-dir", filepath.Join(t.TempDir(), "missing")}
	if code := run(t.Context(), args, &log); code != 1 || !strings.Contains(log.String(), "shell directory:") {
		t.Fatalf("startup %d: %s", code, log.String())
	}
}
