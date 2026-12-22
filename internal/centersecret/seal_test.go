package centersecret

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func TestDecryptRejectsWrongKey(t *testing.T) {
	key, wrong := make([]byte, 32), make([]byte, 32)
	rand.Read(key)
	rand.Read(wrong)
	env, err := Encrypt(key, []byte("task-script"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := Decrypt(key, env)
	if err != nil || !bytes.Equal(pt, []byte("task-script")) {
		t.Fatalf("open: %v %q", err, pt)
	}
	if _, err := Decrypt(wrong, env); !errors.Is(err, ErrDenied) {
		t.Fatalf("wrong key accepted: %v", err)
	}
	if bytes.Contains(env.Ciphertext, []byte("task-script")) {
		t.Fatal("plaintext leaked into envelope")
	}
}
