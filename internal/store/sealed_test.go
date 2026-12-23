package store

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestSealedPutGetIdempotentConflictAndReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	s, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	marker := "SECRET-TASK-NAME-uptime"
	env, err := centersecret.Encrypt(key, []byte(marker))
	if err != nil {
		t.Fatal(err)
	}
	env.WrappedKey = []byte("vault:v1:opaque")
	if err := s.PutSealed(ctx, "content-a", env); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSealed(ctx, "content-a", env); err != nil {
		t.Fatalf("idempotent: %v", err)
	}
	other, err := centersecret.Encrypt(key, []byte("other-task"))
	if err != nil {
		t.Fatal(err)
	}
	other.WrappedKey = []byte("vault:v1:opaque-other")
	if err := s.PutSealed(ctx, "content-a", other); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if err := s.PutSealed(ctx, "bad id!", env); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatalf("bad id: %v", err)
	}
	if err := s.PutSealed(ctx, "empty", centersecret.Envelope{}); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}
	got, err := s.GetSealed(ctx, "content-a")
	if err != nil || !bytes.Equal(got.Ciphertext, env.Ciphertext) {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.GetSealed(ctx, "missing"); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), marker) {
		t.Fatal("plaintext task name in store.json")
	}

	reopened, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reopened.GetSealed(ctx, "content-a")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := centersecret.Decrypt(key, again)
	if err != nil || string(plain) != marker {
		t.Fatalf("open: %q %v", plain, err)
	}
	if !bytes.Equal(again.WrappedKey, env.WrappedKey) {
		t.Fatal("stored wrapped key changed")
	}
}
