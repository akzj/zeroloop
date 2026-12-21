package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
)

func TestExecutorTrustsMultipleWorkers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workers.json")
	var config struct {
		Workers []workerTrustConfig `json:"workers"`
	}
	privateKeys := make(map[string]ed25519.PrivateKey)
	for _, id := range []string{"worker-a", "worker-b"} {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		privateKeys[id] = key
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		filename := id + ".pem"
		if err := os.WriteFile(filepath.Join(dir, filename), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		env := "ZEROLOOP_TEST_" + strings.ToUpper(strings.ReplaceAll(id, "-", "_"))
		t.Setenv(env, strings.Repeat(id, 6))
		config.Workers = append(config.Workers, workerTrustConfig{
			WorkerID: id, SignPublicKey: filename, SealMasterEnv: env, SealRecipient: hex.EncodeToString(make([]byte, 32)),
		})
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	trust, err := loadWorkerTrust(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	p := centertask.Payload{
		Purpose: "content-a", Permission: "content-a", Version: centertask.VersionShellV1,
		TargetID: "node-a", JobID: "job-a", ExpiresAt: now.Add(time.Minute),
	}
	for id, key := range privateKeys {
		p.WorkerID = id
		sig, err := centertask.Sign(key, p)
		if err != nil {
			t.Fatal(err)
		}
		if err := trust.verify("node-a", p, sig, now); err != nil {
			t.Fatalf("verify %s: %v", id, err)
		}
		p.WorkerID = "unknown-worker"
		if err := trust.verify("node-a", p, sig, now); !errors.Is(err, centertask.ErrInvalid) {
			t.Fatalf("unknown Worker: %v", err)
		}
	}
	p.WorkerID = "worker-b"
	sig, err := centertask.Sign(privateKeys["worker-a"], p)
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.verify("node-a", p, sig, now); !errors.Is(err, centertask.ErrInvalid) {
		t.Fatalf("accepted a job signed with another Worker's key: %v", err)
	}
	a, b := trust["worker-a"], trust["worker-b"]
	sealed, err := centersecret.Seal(a.master, a.recipient, []byte("pwd"))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := centersecret.Open(a.master, a.recipient, sealed); err != nil || string(plain) != "pwd" {
		t.Fatalf("open input: %q %v", plain, err)
	}
	if _, err := centersecret.Open(b.master, b.recipient, sealed); !errors.Is(err, centersecret.ErrDenied) {
		t.Fatalf("expected distinct Worker seal configuration: %v", err)
	}
}
