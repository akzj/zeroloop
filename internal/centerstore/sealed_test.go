package centerstore

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centersecret"
)

func TestSealedPutGetIdempotentConflictAndReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	s, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	var recipient [32]byte
	if _, err := rand.Read(recipient[:]); err != nil {
		t.Fatal(err)
	}
	marker := "SECRET-TASK-NAME-uptime"
	env, err := centersecret.Seal(master, recipient, []byte(marker))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutSealed(ctx, "content-a", env); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSealed(ctx, "content-a", env); err != nil {
		t.Fatalf("idempotent: %v", err)
	}
	other, err := centersecret.Seal(master, recipient, []byte("other-task"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutSealed(ctx, "content-a", other); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if err := s.PutSealed(ctx, "bad id!", env); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad id: %v", err)
	}
	if err := s.PutSealed(ctx, "empty", centersecret.Envelope{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}
	got, err := s.GetSealed(ctx, "content-a")
	if err != nil || !bytes.Equal(got.Ciphertext, env.Ciphertext) {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.GetSealed(ctx, "missing"); !errors.Is(err, ErrNotFound) {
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
	plain, err := centersecret.Open(master, recipient, again)
	if err != nil || string(plain) != marker {
		t.Fatalf("open: %q %v", plain, err)
	}
	var otherRecipient [32]byte
	copy(otherRecipient[:], recipient[:])
	otherRecipient[0] ^= 0xff
	if _, err := centersecret.Open(master, otherRecipient, again); !errors.Is(err, centersecret.ErrDenied) {
		t.Fatalf("wrong recipient: %v", err)
	}
}
