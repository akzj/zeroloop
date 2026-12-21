package centersecret

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func TestSealRejectsRecipientSwap(t *testing.T) {
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	var a, b [32]byte
	if _, err := rand.Read(a[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	env, err := Seal(master, a, []byte("task-script"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := Open(master, a, env)
	if err != nil || !bytes.Equal(pt, []byte("task-script")) {
		t.Fatalf("open: %v %q", err, pt)
	}
	if _, err := Open(master, b, env); !errors.Is(err, ErrDenied) {
		t.Fatalf("recipient swap accepted: %v", err)
	}
	if bytes.Contains(env.Ciphertext, []byte("task-script")) || bytes.Contains(env.WrappedKey, []byte("task-script")) {
		t.Fatal("plaintext leaked into envelope")
	}
}
