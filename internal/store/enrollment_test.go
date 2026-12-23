package store

import (
	"crypto/sha256"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestInviteConcurrentBindingAndRecovery(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.json")
	s := openTestJSON(t, path)
	spec := storeprotocol.InvitationSpec{ID: "ticket", ExecutorID: "exec-a", Name: "db", TokenHash: sha256.Sum256([]byte("fixture token")), ExpiresAt: time.Now().Add(time.Minute).UTC()}
	if err := s.CreateExecutorInvite(ctx, "operator", spec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "different", "db"); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("reserved name: %v", err)
	}
	keys := [][32]byte{sha256.Sum256([]byte("fixture key one")), sha256.Sum256([]byte("fixture key two"))}
	if _, err := s.RedeemExecutorInvite(ctx, spec.ID, keys[0], keys[1]); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("wrong token: %v", err)
	}
	start := make(chan struct{})
	type attempt struct {
		key [32]byte
		err error
	}
	out := make(chan attempt, len(keys))
	for _, key := range keys {
		go func() {
			<-start
			_, err := s.RedeemExecutorInvite(ctx, spec.ID, spec.TokenHash, key)
			out <- attempt{key, err}
		}()
	}
	close(start)
	var winner [32]byte
	for range keys {
		got := <-out
		if got.err == nil {
			if winner != ([32]byte{}) {
				t.Fatal("different keys both accepted")
			}
			winner = got.key
		} else if !errors.Is(got.err, storeprotocol.ErrFenced) {
			t.Fatal(got.err)
		}
	}
	if winner == ([32]byte{}) {
		t.Fatal("no invite winner")
	}
	s = openTestJSON(t, path)
	node := centeridentity.Node{Role: centeridentity.Executor, ID: "exec-a"}
	b, err := s.Binding(ctx, node)
	if err != nil || !b.Enabled || b.PublicKeyHash != winner {
		t.Fatalf("binding: %+v %v", b, err)
	}
	if got, err := s.RedeemExecutorInvite(ctx, spec.ID, spec.TokenHash, winner); err != nil || got.ID != node.ID {
		t.Fatalf("same-key retry: %+v %v", got, err)
	}
	if audit, err := s.AuditAfter(ctx, 0, 10); err != nil || len(audit) != 1 || audit[0].ExecutorID != node.ID {
		t.Fatalf("audit: %+v %v", audit, err)
	}
	if _, err := s.RevokeExecutor(ctx, "operator", node.ID); err != nil {
		t.Fatal(err)
	}
	if b, err := s.Binding(ctx, node); err != nil || b.Enabled {
		t.Fatalf("revoked binding: %+v %v", b, err)
	}
	if _, err := s.RedeemExecutorInvite(ctx, spec.ID, spec.TokenHash, winner); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("retry after revoke: %v", err)
	}
}

func TestExpiredInviteCannotEnroll(t *testing.T) {
	ctx := t.Context()
	s := openTestJSON(t, filepath.Join(t.TempDir(), "state.json"))
	start := time.Now()
	s.now = func() time.Time { return start }
	old := storeprotocol.InvitationSpec{ID: "old", ExecutorID: "old-id", Name: "db", TokenHash: sha256.Sum256([]byte("fixture old")), ExpiresAt: start.Add(time.Minute)}
	if err := s.CreateExecutorInvite(ctx, "operator", old); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return old.ExpiresAt }
	if _, err := s.RedeemExecutorInvite(ctx, old.ID, old.TokenHash, [32]byte{1}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("expired invite: %v", err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", old.ExecutorID, "other"); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("old registration ID reused: %v", err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "new-id", "db"); err != nil {
		t.Fatal(err)
	}
}
