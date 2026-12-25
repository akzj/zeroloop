package keyservice

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"golang.org/x/crypto/chacha20poly1305"
)

type testWorkspaces map[string]centerprotocol.WorkspaceAccess

func (w testWorkspaces) WorkspaceAccess(_ context.Context, id string) (centerprotocol.WorkspaceAccess, error) {
	scope, ok := w[id]
	if !ok {
		return scope, storeprotocol.ErrNotFound
	}
	return scope, nil
}

type memoryStore struct {
	jobReads map[string]storeprotocol.JobRead
	sealed   map[string]centersecret.Envelope
	jobs     map[string]centerprotocol.Job
}

func (m memoryStore) ReadAgentJob(_ context.Context, q storeprotocol.JobReadRequest) (storeprotocol.JobRead, error) {
	view, ok := m.jobReads[q.ID]
	if !ok || !q.Scope.Owns(view.Job) {
		return storeprotocol.JobRead{}, storeprotocol.ErrNotFound
	}
	return view, nil
}

func (m memoryStore) Job(_ context.Context, id string) (centerprotocol.Job, error) {
	job, ok := m.jobs[id]
	if !ok {
		return job, storeprotocol.ErrNotFound
	}
	return job, nil
}

func (m memoryStore) GetSealed(_ context.Context, id string) (centersecret.Envelope, error) {
	env, ok := m.sealed[id]
	if !ok {
		return env, storeprotocol.ErrNotFound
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
	workspaces := testWorkspaces{"ws": {WorkerID: "worker", Owner: owner}}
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
	t.Run("release status API", func(t *testing.T) {
		h, err := s.Routes([]Caller{{Identity: Identity{Role: Executor, Node: "exec"}, Token: strings.Repeat("a", 32)}, {Identity: Identity{Role: Authority}, Token: strings.Repeat("b", 32)}})
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(h)
		defer server.Close()
		client := &Client{http: server.Client(), base: server.URL, token: strings.Repeat("a", 32)}
		if got, err := client.GetReleaseStatus(ctx, "ticket"); err != nil || got != ReleaseStatusPending {
			t.Fatalf("pending: %q %v", got, err)
		}
		client.token = strings.Repeat("b", 32)
		if got, err := client.GetReleaseStatusFor(ctx, "exec", "ticket"); err != nil || got != ReleaseStatusPending {
			t.Fatalf("authority: %q %v", got, err)
		}
		if _, err := client.GetReleaseStatusFor(ctx, "exec-other", "ticket"); !errors.Is(err, ErrDenied) {
			t.Fatalf("wrong node: %v", err)
		}
		rejected := req
		rejected.TicketID = "rejected-ticket"
		if err := s.Submit(ctx, "exec", rejected); err != nil {
			t.Fatal(err)
		}
		if err := s.Decide(ctx, owner, rejected.TicketID, false); err != nil {
			t.Fatal(err)
		}
		if got, err := client.GetReleaseStatusFor(ctx, "exec", rejected.TicketID); err != nil || got != ReleaseStatusRejected {
			t.Fatalf("rejected: %q %v", got, err)
		}
	})
	own, ownErr := s.Pending(ctx, owner)
	foreign, foreignErr := s.Pending(ctx, other)
	if ownErr != nil || foreignErr != nil || len(own) != 1 || len(foreign) != 0 {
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
	if got, err := s.GetReleaseStatus(ctx, "exec", "ticket"); err != nil || got != ReleaseStatusReleased {
		t.Fatalf("released: %q %v", got, err)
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
	if got, err := s.GetReleaseStatus(ctx, "exec", "ticket"); err != nil || got != ReleaseStatusExpired {
		t.Fatalf("expired: %q %v", got, err)
	}
	if _, _, err := s.Collect(ctx, "exec", "ticket"); !errors.Is(err, ErrDenied) {
		t.Fatal("expired release collected")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

type nodeRegistry func(context.Context, centeridentity.Node) (centeridentity.Binding, error)

func (r nodeRegistry) Binding(ctx context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	return r(ctx, node)
}

func TestRevokedWorkerCannotReadOrRegisterJobs(t *testing.T) {
	ctx := t.Context()
	owner := centerpolicy.Subject{Issuer: "https://issuer.example", ID: "owner"}
	store := memoryStore{sealed: map[string]centersecret.Envelope{}}
	s, err := Open(filepath.Join(t.TempDir(), "state.json"), "logs", testWorkspaces{
		"ws": {Owner: owner, WorkerID: "worker"},
	}, nil, testTransit{}, store)
	if err != nil {
		t.Fatal(err)
	}
	workerEnabled, executorEnabled, offline := true, true, false
	s.Registry = nodeRegistry(func(_ context.Context, n centeridentity.Node) (centeridentity.Binding, error) {
		if offline {
			return centeridentity.Binding{}, storeprotocol.ErrUnavailable
		}
		return centeridentity.Binding{Node: n, Enabled: n.Role == centeridentity.Worker && workerEnabled || n.Role == centeridentity.Executor && executorEnabled}, nil
	})
	job := Job{ID: "job", Workspace: "ws", Agent: "agent", Executor: "executor",
		ContentRef: "object", ContentHash: strings.Repeat("0", 64)}
	if err := s.Register(ctx, "worker", job); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.SealSnapshot(ctx, job.Executor, job.ID, []byte("snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	store.sealed[job.ID+"-logs"], err = s.Seal(ctx, job.Executor, job.ID, []byte("logs"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(ctx, "worker", centerpolicy.Subject{}, job); err != nil {
		t.Fatal(err)
	}
	for _, unavailable := range []bool{false, true} {
		workerEnabled, offline = unavailable, unavailable
		if _, err := s.OpenSnapshot(ctx, "worker", job, snapshot); !errors.Is(err, ErrDenied) {
			t.Fatalf("snapshot while revoked or offline: %v", err)
		}
		if _, err := s.Read(ctx, "worker", centerpolicy.Subject{}, job); !errors.Is(err, ErrDenied) {
			t.Fatalf("final output while revoked or offline: %v", err)
		}
		if err := s.Register(ctx, "worker", job); !errors.Is(err, ErrDenied) {
			t.Fatalf("registration while revoked or offline: %v", err)
		}
		if plain, err := s.Read(ctx, "", owner, job); err != nil || string(plain) != "logs" {
			t.Fatalf("owner lost history access: %v", err)
		}
	}
	workerEnabled, executorEnabled, offline = true, false, false
	if err := s.Register(ctx, "worker", job); !errors.Is(err, ErrDenied) {
		t.Fatalf("registration for revoked Executor: %v", err)
	}
	if err := s.Submit(ctx, job.Executor, Request{JobID: job.ID, TicketID: "ticket", Purpose: "diagnosis", Recipient: bytes.Repeat([]byte{1}, 32)}); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked Executor could submit approval request: %v", err)
	}
}
