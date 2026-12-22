// Package centersecret protects task scripts and async logs before disk.
// Center stores only ciphertext and wrapped keys.
package centersecret

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
	"io"
)

var (
	ErrInvalid = errors.New("invalid sealed payload")
	ErrDenied  = errors.New("unwrap denied")
)

// Envelope is safe to persist. Plaintext never appears in this structure.
type Envelope struct {
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
	WrappedKey []byte `json:"wrapped_key"`
}

// IsTransitWrap reports whether the wrapped key uses the Vault Transit format.
func IsTransitWrap(wrapped []byte) bool { return bytes.HasPrefix(wrapped, []byte("vault:v")) }

// Seal encrypts plaintext with a fresh data key and wraps that key to recipient.
func Seal(master []byte, recipientPub [32]byte, plaintext []byte) (Envelope, error) {
	if len(master) < 32 || len(plaintext) == 0 || len(plaintext) > 16<<20 {
		return Envelope{}, ErrInvalid
	}
	var dataKey [32]byte
	if _, err := rand.Read(dataKey[:]); err != nil {
		return Envelope{}, err
	}
	aead, err := chacha20poly1305.New(dataKey[:])
	if err != nil {
		return Envelope{}, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return Envelope{}, err
	}
	ct := aead.Seal(nil, nonce, plaintext, nil)
	wrapped, err := wrapKey(master, recipientPub, dataKey[:])
	if err != nil {
		return Envelope{}, err
	}
	return Envelope{Nonce: nonce, Ciphertext: ct, WrappedKey: wrapped}, nil
}

// Open unwraps with the master and original recipient binding. A different
// recipient public key must fail.
func Open(master []byte, recipientPub [32]byte, env Envelope) ([]byte, error) {
	key, err := unwrapKey(master, recipientPub, env.WrappedKey)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, ErrInvalid
	}
	if len(env.Nonce) != aead.NonceSize() {
		return nil, ErrInvalid
	}
	pt, err := aead.Open(nil, env.Nonce, env.Ciphertext, nil)
	if err != nil {
		return nil, ErrDenied
	}
	return pt, nil
}

func wrapKey(master []byte, recipient [32]byte, dataKey []byte) ([]byte, error) {
	kek, err := derive(master, recipient[:], "wrap")
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(kek)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return append(nonce, aead.Seal(nil, nonce, dataKey, recipient[:])...), nil
}

func unwrapKey(master []byte, recipient [32]byte, wrapped []byte) ([]byte, error) {
	kek, err := derive(master, recipient[:], "wrap")
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(kek)
	if err != nil {
		return nil, ErrInvalid
	}
	if len(wrapped) <= aead.NonceSize() {
		return nil, ErrInvalid
	}
	nonce, ct := wrapped[:aead.NonceSize()], wrapped[aead.NonceSize():]
	key, err := aead.Open(nil, nonce, ct, recipient[:])
	if err != nil {
		return nil, ErrDenied
	}
	return key, nil
}

func derive(master, salt []byte, info string) ([]byte, error) {
	r := hkdf.New(sha256.New, master, salt, []byte(info))
	out := make([]byte, 32)
	if _, err := io.ReadFull(r, out); err != nil {
		return nil, err
	}
	return out, nil
}
