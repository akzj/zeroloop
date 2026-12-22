// Package centersecret encrypts individual task objects with a data key.
package centersecret

import (
	"bytes"
	"crypto/rand"
	"errors"

	"golang.org/x/crypto/chacha20poly1305"
)

var (
	ErrInvalid = errors.New("invalid sealed payload")
	ErrDenied  = errors.New("unwrap denied")
)

type Envelope struct {
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
	WrappedKey []byte `json:"wrapped_key"`
}

func (e Envelope) Equal(other Envelope) bool {
	return bytes.Equal(e.Nonce, other.Nonce) && bytes.Equal(e.Ciphertext, other.Ciphertext) &&
		bytes.Equal(e.WrappedKey, other.WrappedKey)
}

func IsTransitWrap(wrapped []byte) bool { return bytes.HasPrefix(wrapped, []byte("vault:v")) }

func Encrypt(key, plaintext []byte) (Envelope, error) {
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return Envelope{}, ErrInvalid
	}
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	return Envelope{Nonce: nonce, Ciphertext: aead.Seal(nil, nonce, plaintext, nil)}, nil
}

func Decrypt(key []byte, env Envelope) ([]byte, error) {
	aead, err := chacha20poly1305.New(key)
	if err != nil || len(env.Nonce) != chacha20poly1305.NonceSize {
		return nil, ErrInvalid
	}
	plain, err := aead.Open(nil, env.Nonce, env.Ciphertext, nil)
	if err != nil {
		return nil, ErrDenied
	}
	return plain, nil
}
