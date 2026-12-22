package main

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centersecret"
)

func TestMirrorSealedLogsOmitsPlaintext(t *testing.T) {
	dir := t.TempDir()
	key := make([]byte, 32)
	rand.Read(key)
	marker := "SECRET-STDOUT-MARKER-42"
	opts := connectOpts{sealDir: dir}
	env, err := centersecret.Encrypt(key, []byte(marker))
	if err != nil {
		t.Fatal(err)
	}
	env.WrappedKey = []byte("vault:v1:sealed")
	if err := mirrorSealedLogs(opts, "job-seal-1", env); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "job-seal-1.sealed.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), marker) {
		t.Fatal("plaintext in sealed file")
	}
	var disk centersecret.Envelope
	if json.Unmarshal(raw, &disk) != nil {
		t.Fatalf("disk json: %s", raw)
	}
	plain, err := centersecret.Decrypt(key, disk)
	if err != nil || string(plain) != marker {
		t.Fatalf("open: %q %v", plain, err)
	}
}
