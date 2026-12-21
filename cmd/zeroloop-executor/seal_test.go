package main

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealTaskOutputOmitsPlaintext(t *testing.T) {
	dir := t.TempDir()
	var recipient [32]byte
	if _, err := rand.Read(recipient[:]); err != nil {
		t.Fatal(err)
	}
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZEROLOOP_TEST_SEAL_MASTER", string(master))
	marker := "SECRET-STDOUT-MARKER-42"
	opts := connectOpts{
		sealDir: dir, sealMasterEnv: "ZEROLOOP_TEST_SEAL_MASTER",
		sealRecipientHex: hex.EncodeToString(recipient[:]),
	}
	ref, err := sealTaskOutput(opts, "job-seal-1", marker)
	if err != nil || ref != "job-seal-1" {
		t.Fatalf("seal: %q %v", ref, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "job-seal-1.sealed.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), marker) {
		t.Fatal("plaintext in sealed file")
	}
}
