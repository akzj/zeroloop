package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestNodeAuthorityPersistsBindingsAndFencesRetriesAfterRevocation(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.json")
	open := func() *JSON {
		t.Helper()
		s, err := OpenJSON(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	for _, req := range []storeprotocol.EnrollNodeRequest{
		{Node: centeridentity.Node{Role: centeridentity.Executor, ID: "executor-a"}, Name: "db", TLSHash: [32]byte{1}, Actor: "operator@example.test"},
		{Node: centeridentity.Node{Role: centeridentity.Worker, ID: "worker-a"}, TLSHash: [32]byte{2}, WorkerSignKey: make([]byte, 32), Actor: "operator"},
	} {
		for range 2 {
			if err := s.EnrollNode(ctx, req); err != nil {
				t.Fatal(err)
			}
		}
		s = open()
		binding, err := s.AuthoritativeBinding(ctx, req.Node)
		if err != nil || !binding.Enabled || binding.PublicKeyHash != req.TLSHash {
			t.Fatalf("binding after reopening Store: %+v, %v", binding, err)
		}
		revoke := storeprotocol.RevokeNodeRequest{Node: req.Node, Actor: "admin@example.test"}
		for range 2 {
			if err := s.RevokeNode(ctx, revoke); err != nil {
				t.Fatal(err)
			}
		}
		s = open()
		binding, err = s.AuthoritativeBinding(ctx, req.Node)
		if err != nil || binding.Enabled {
			t.Fatalf("binding after revocation: %+v, %v", binding, err)
		}
		if err := s.EnrollNode(ctx, req); !errors.Is(err, storeprotocol.ErrFenced) {
			t.Fatalf("enrollment retry after revocation: %v", err)
		}
	}
	if len(s.state.NodeEvents) != 4 {
		t.Fatalf("expected four node events after retries, got %d", len(s.state.NodeEvents))
	}
}
