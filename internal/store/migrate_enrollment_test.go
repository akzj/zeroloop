package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestImportRetainsNodePinsAndExpiresAllInvites(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	source := filepath.Join(dir, "old.json")
	target := filepath.Join(dir, "nodes.json")
	store, err := OpenJSON(source)
	if err != nil {
		t.Fatal(err)
	}
	token := [32]byte{1}
	key := [32]byte{2}
	for _, id := range []string{"redeemed", "pending"} {
		spec := storeprotocol.InvitationSpec{ID: id, ExecutorID: id, Name: id, TokenHash: token, ExpiresAt: time.Now().Add(time.Minute)}
		if err := store.CreateExecutorInvite(ctx, "operator", spec); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.RedeemExecutorInvite(ctx, "redeemed", token, key); err != nil {
		t.Fatal(err)
	}
	if err := ImportEnrollment(source, target); err != nil {
		t.Fatal(err)
	}
	if err := ImportEnrollment(source, target); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("import overwrote its destination: %v", err)
	}
	authority, err := OpenJSON(target)
	if err != nil {
		t.Fatal(err)
	}
	node := centeridentity.Node{ID: "redeemed", Role: centeridentity.Executor}
	binding, err := authority.Binding(ctx, node)
	if err != nil || !binding.Enabled || binding.PublicKeyHash != key {
		t.Fatalf("imported binding: %+v %v", binding, err)
	}
	for _, id := range []string{"redeemed", "pending"} {
		if _, err := authority.RedeemExecutorInvite(ctx, id, token, key); !errors.Is(err, storeprotocol.ErrFenced) {
			t.Fatalf("old %s token remained valid: %v", id, err)
		}
	}
}
