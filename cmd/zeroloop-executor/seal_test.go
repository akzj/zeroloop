package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centersecret"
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
	t.Setenv("ZEROLOOP_TEST_SEAL_MASTER", hex.EncodeToString(master))
	marker := "SECRET-STDOUT-MARKER-42"
	opts := connectOpts{
		sealDir: dir, sealMasterEnv: "ZEROLOOP_TEST_SEAL_MASTER",
		sealRecipientHex: hex.EncodeToString(recipient[:]),
	}
	env, err := sealTaskOutput(opts, "job-seal-1", marker, master, recipient)
	if err != nil || len(env.Ciphertext) == 0 {
		t.Fatalf("seal: %+v %v", env, err)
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
	plain, err := centersecret.Open(master, recipient, disk)
	if err != nil || string(plain) != marker {
		t.Fatalf("open: %q %v", plain, err)
	}
}
