package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/storeprotocol"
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

func TestFileCapacityRequiresStructuredInput(t *testing.T) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]*ecdh.PrivateKey{centersecret.KeyID(key.PublicKey().Bytes()): key}
	script, err := centerprotocol.EncodeFileJob(centerprotocol.ToolReadFile, centerprotocol.FileRequest{Ranges: []centerprotocol.FileRange{{Path: "sample", Start: 1, End: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"pwd", centerprotocol.FileJobPrefix + "invalid", script} {
		scope := centersecret.Scope{JobID: "job", Purpose: centersecret.Input, Ref: "ref"}
		env, err := centersecret.SealEdge(scope, []byte(input), key.PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		raw, err := storeprotocol.EncodeSealed(env)
		if err != nil {
			t.Fatal(err)
		}
		p := centertask.Payload{JobID: "job", Permission: "ref", ParamsHash: centertask.FileParamsHash(), ContentHash: centertask.HashContent(env.SignedBytes())}
		got, err := openSealedCommand(centerexecutor.Offer{Sealed: raw}, p, keys)
		if input == script {
			if err != nil || got != script {
				t.Fatalf("valid file request: %v", err)
			}
		} else if !errors.Is(err, centertask.ErrInvalid) || got != "" {
			t.Fatalf("invalid file request: %v", err)
		}
	}
}
