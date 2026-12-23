package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestWorkerRegisterBindingAndRevoke(t *testing.T) {
	s, err := OpenJSON(filepath.Join(t.TempDir(), "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var key [32]byte
	key[0] = 7
	w, err := s.RegisterWorker(ctx, "worker-a", key)
	if err != nil || w.State != storeprotocol.WorkerActive {
		t.Fatalf("register: %+v %v", w, err)
	}
	if _, err := s.RegisterWorker(ctx, "worker-a", key); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("dup: %v", err)
	}
	b, err := s.Binding(ctx, centeridentity.Node{Role: centeridentity.Worker, ID: "worker-a"})
	if err != nil || !b.Enabled || b.PublicKeyHash != key {
		t.Fatalf("binding: %+v %v", b, err)
	}
	if _, err := s.RevokeWorker(ctx, "worker-a"); err != nil {
		t.Fatal(err)
	}
	b, err = s.Binding(ctx, centeridentity.Node{Role: centeridentity.Worker, ID: "worker-a"})
	if err != nil || b.Enabled {
		t.Fatalf("revoked binding: %+v %v", b, err)
	}
}
