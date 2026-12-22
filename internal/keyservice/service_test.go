package keyservice

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"errors"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerstore"
	"golang.org/x/crypto/chacha20poly1305"
)

type memoryStore struct {
	sealed map[string]centersecret.Envelope
	jobs   map[string]centerprotocol.Job
}

func (m memoryStore) Job(_ context.Context, id string) (centerprotocol.Job, error) {
	job, ok := m.jobs[id]
	if !ok {
		return job, centerstore.ErrNotFound
	}
	return job, nil
}

func (m memoryStore) GetSealed(_ context.Context, id string) (centersecret.Envelope, error) {
	env, ok := m.sealed[id]
	if !ok {
		return env, centerstore.ErrNotFound
	}
	return env, nil
}

type boundKey struct{ binding, key []byte }
type testTransit map[string]boundKey

func (v testTransit) Wrap(_ context.Context, _ string, binding, key []byte) ([]byte, error) {
	id := "vault:v1:" + string(binding)
	v[id] = boundKey{bytes.Clone(binding), bytes.Clone(key)}
	return []byte(id), nil
}
func (v testTransit) Unwrap(_ context.Context, _ string, binding, wrap []byte) ([]byte, error) {
	entry, ok := v[string(wrap)]
	if !ok || !bytes.Equal(entry.binding, binding) {
		return nil, ErrDenied
	}
	return bytes.Clone(entry.key), nil
}

func TestFinalOutputAndDurableRecipientRelease(t *testing.T) {
	ctx := context.Background()
	store, vault := memoryStore{sealed: map[string]centersecret.Envelope{}}, testTransit{}
	path := filepath.Join(t.TempDir(), "approvals.json")
	owner := centerpolicy.Subject{Issuer: "https://idp.example", ID: "owner"}
	other := centerpolicy.Subject{Issuer: owner.Issuer, ID: "other"}
	workspaces := map[string]Workspace{"ws": {Worker: "worker", Owner: owner}}
	executors := map[string]bool{"exec": true, "exec-other": true}
	s, err := Open(path, "logs", workspaces, executors, vault, store)
	if err != nil {
		t.Fatal(err)
	}
	job := Job{ID: "job", Workspace: "ws", Agent: "agent.v1", Executor: "exec"}
	job2 := job
	job2.ID = "job2"
	if !errors.Is(s.register(ctx, "other", job), ErrDenied) {
		t.Fatal("wrong worker registered a job")
	}
	for _, j := range []Job{job, job2} {
		if err := s.register(ctx, "worker", j); err != nil {
			t.Fatal(err)
		}
	}
	expected := []byte("final output")
	env, err := s.Seal(ctx, "exec", job.ID, expected)
	if err != nil {
		t.Fatal(err)
	}
	store.sealed["job-logs"] = env
	if retry, err := s.Seal(ctx, "exec", job.ID, expected); err != nil || version(retry) != version(env) {
		t.Fatal("seal retry changed the object")
	}
	for _, reader := range []struct {
		user   centerpolicy.Subject
		worker string
	}{{user: owner}, {worker: "worker"}} {
		plain, err := s.Read(ctx, reader.worker, reader.user, job)
		if err != nil || !bytes.Equal(plain, expected) {
			t.Fatal("authorized read failed", err)
		}
	}
	if _, err := s.Read(ctx, "", other, job); !errors.Is(err, ErrDenied) {
		t.Fatal("other user read the output")
	}
	store.sealed["job2-logs"] = env
	if _, err := s.Read(ctx, "", owner, job2); !errors.Is(err, ErrDenied) {
		t.Fatal("cross-job envelope replay succeeded")
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{JobID: "job", TicketID: "ticket", Purpose: "diagnosis", Recipient: key.PublicKey().Bytes()}
	if !errors.Is(s.Submit(ctx, "exec-other", req), ErrDenied) {
		t.Fatal("wrong node requested access")
	}
	if err := s.Submit(ctx, "exec", req); err != nil {
		t.Fatal(err)
	}
	if len(s.Pending(owner)) != 1 || len(s.Pending(other)) != 0 {
		t.Fatal("incorrect pending scope")
	}
	if _, _, err := s.Collect(ctx, "exec", "ticket"); !errors.Is(err, ErrDenied) {
		t.Fatal("collected prior to approval")
	}
	tampered := env
	tampered.Ciphertext = bytes.Clone(env.Ciphertext)
	tampered.Ciphertext[0] ^= 1
	store.sealed["job-logs"] = tampered
	if err := s.Decide(ctx, owner, "ticket", true); !errors.Is(err, ErrDenied) {
		t.Fatal("approved a replaced object")
	}
	store.sealed["job-logs"] = env
	if err := s.Decide(ctx, other, "ticket", true); !errors.Is(err, ErrDenied) {
		t.Fatal("non-owner approved")
	}
	oldPath := s.path
	s.path = filepath.Join(t.TempDir(), "missing", "state.json")
	if err := s.Decide(ctx, owner, "ticket", true); !errors.Is(err, ErrUnavailable) {
		t.Fatal("failed write was not surfaced")
	}
	if _, _, err := s.Collect(ctx, "exec", "ticket"); !errors.Is(err, ErrDenied) {
		t.Fatal("failed write released key")
	}
	s.path = oldPath
	if err := s.Decide(ctx, owner, "ticket", true); err != nil {
		t.Fatal(err)
	}
	meta, first, err := s.Collect(ctx, "exec", "ticket")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Log.WrappedKey) != 0 {
		t.Fatal("unnecessary Vault wrap returned")
	}

	s, err = Open(path, "logs", workspaces, executors, vault, store)
	if err != nil {
		t.Fatal(err)
	}
	_, retry, err := s.Collect(ctx, "exec", "ticket")
	if err != nil || !bytes.Equal(first.SealedKey, retry.SealedKey) {
		t.Fatal("release retry changed", err)
	}
	if _, _, err := s.Collect(ctx, "exec-other", "ticket"); !errors.Is(err, ErrDenied) {
		t.Fatal("wrong node collected")
	}
	recipient, err := hpke.NewDHKEMPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dek, err := hpke.Open(recipient, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), ReleaseInfo(meta), retry.SealedKey)
	if err != nil {
		t.Fatal(err)
	}
	wrongKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrongRecipient, err := hpke.NewDHKEMPrivateKey(wrongKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hpke.Open(wrongRecipient, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), ReleaseInfo(meta), retry.SealedKey); err == nil {
		t.Fatal("different recipient opened release")
	}
	aead, err := chacha20poly1305.New(dek)
	if err != nil {
		t.Fatal(err)
	}
	got, err := aead.Open(nil, retry.Log.Nonce, retry.Log.Ciphertext, nil)
	if err != nil || !bytes.Equal(got, expected) {
		t.Fatal("recipient could not open final output", err)
	}
	s.now = func() time.Time { return meta.ExpiresAt }
	if _, _, err := s.Collect(ctx, "exec", "ticket"); !errors.Is(err, ErrDenied) {
		t.Fatal("expired release collected")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
