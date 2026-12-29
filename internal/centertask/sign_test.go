package centertask

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
	"time"
)

func TestWorkerSignatureRejectsCenterTamperAndReplay(t *testing.T) {
	_, workerKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub := workerKey.Public().(ed25519.PublicKey)
	p := Payload{
		WorkerID: "worker-a", Purpose: "uptime", Version: "v1",
		ContentHash: HashContent([]byte("argv")), ParamsHash: HashContent([]byte("{}")),
		Permission: "uptime", TargetID: "node-a", JobID: "job-1",
		ExpiresAt: time.Now().Add(time.Minute),
	}
	sig, err := Sign(workerKey, p)
	if err != nil {
		t.Fatal(err)
	}
	replay := NewMemoryReplay()
	if err := Verify(pub, p, sig, time.Now(), replay); err != nil {
		t.Fatal(err)
	}
	tampered := p
	tampered.TimeoutSec = 7200
	if err := Verify(pub, tampered, sig, time.Now(), NewMemoryReplay()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("deadline change accepted: %v", err)
	}
	tampered = p
	tampered.ContentHash = HashContent([]byte("evil"))
	if err := Verify(pub, tampered, sig, time.Now(), NewMemoryReplay()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tamper accepted: %v", err)
	}
	if err := Verify(pub, p, sig, time.Now(), replay); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay accepted: %v", err)
	}
	if err := Verify(pub, p, sig, p.ExpiresAt.Add(time.Second), NewMemoryReplay()); !errors.Is(err, ErrExpired) {
		t.Fatalf("expiry accepted: %v", err)
	}
}
