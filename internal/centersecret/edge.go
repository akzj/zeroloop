package centersecret

import (
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	EdgeVersion = 1
	Input       = "job-input"
	Snapshot    = "output-snapshot"
	FinalOutput = "final-output"
)

type Scope struct {
	JobID, Purpose, Ref string
}

type Recipient struct {
	KeyID string `json:"key_id"`
	EDK   []byte `json:"edk"`
}

func KeyID(public []byte) string {
	digest := sha256.Sum256(public)
	return hex.EncodeToString(digest[:])
}

func (e Envelope) Valid() bool {
	if len(e.Nonce) == 0 || len(e.Ciphertext) == 0 || len(e.Ciphertext) > 1<<20 {
		return false
	}
	if e.Version == 0 {
		return len(e.Recipients) == 0 && len(e.WrappedKey) != 0
	}
	if e.Version != EdgeVersion || len(e.WrappedKey) != 0 || len(e.Nonce) != chacha20poly1305.NonceSize ||
		len(e.Ciphertext) < chacha20poly1305.Overhead || len(e.Recipients) == 0 || len(e.Recipients) > 2 {
		return false
	}
	for i, recipient := range e.Recipients {
		if len(recipient.KeyID) != sha256.Size*2 || len(recipient.EDK) != 80 {
			return false
		}
		if _, err := hex.DecodeString(recipient.KeyID); err != nil || i > 0 && e.Recipients[0].KeyID == recipient.KeyID {
			return false
		}
	}
	return true
}

// SignedBytes preserves the legacy Worker signature input for stored jobs.
func (e Envelope) SignedBytes() []byte {
	if e.Version == 0 {
		return e.Ciphertext
	}
	raw, _ := json.Marshal(e)
	return raw
}

func (scope Scope) dataInfo() []byte {
	raw, _ := json.Marshal([]string{"zeroloop-edge-object-v1", scope.JobID, scope.Purpose, scope.Ref})
	return raw
}

func (scope Scope) keyInfo(e Envelope, keyID string) []byte {
	digest := sha256.Sum256(e.Ciphertext)
	raw, _ := json.Marshal([]any{"zeroloop-edge-dek-v1", scope.dataInfo(), keyID, e.Nonce, digest})
	return raw
}

func SealEdge(scope Scope, plain []byte, publicKeys ...*ecdh.PublicKey) (Envelope, error) {
	key := make([]byte, chacha20poly1305.KeySize)
	rand.Read(key)
	defer clear(key)
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return Envelope{}, err
	}
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	e := Envelope{Version: EdgeVersion, Nonce: nonce, Ciphertext: aead.Seal(nil, nonce, plain, scope.dataInfo())}
	for _, publicKey := range publicKeys {
		pk, err := hpke.NewDHKEMPublicKey(publicKey)
		if err != nil {
			return Envelope{}, err
		}
		id := KeyID(publicKey.Bytes())
		edk, err := hpke.Seal(pk, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), scope.keyInfo(e, id), key)
		if err != nil {
			return Envelope{}, err
		}
		e.Recipients = append(e.Recipients, Recipient{KeyID: id, EDK: edk})
	}
	if !e.Valid() {
		return Envelope{}, ErrInvalid
	}
	return e, nil
}

func UnwrapEdge(scope Scope, e Envelope, keys map[string]*ecdh.PrivateKey) ([]byte, error) {
	if e.Version != EdgeVersion || !e.Valid() {
		return nil, ErrInvalid
	}
	for _, recipient := range e.Recipients {
		private := keys[recipient.KeyID]
		if private == nil {
			continue
		}
		key, err := hpke.NewDHKEMPrivateKey(private)
		if err != nil {
			return nil, ErrInvalid
		}
		dek, err := hpke.Open(key, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), scope.keyInfo(e, recipient.KeyID), recipient.EDK)
		if err != nil {
			return nil, ErrDenied
		}
		return dek, nil
	}
	return nil, ErrDenied
}

func OpenEdgeData(scope Scope, e Envelope, key []byte) ([]byte, error) {
	aead, err := chacha20poly1305.New(key)
	if err != nil || len(e.Nonce) != chacha20poly1305.NonceSize || e.Version != EdgeVersion {
		return nil, ErrInvalid
	}
	plain, err := aead.Open(nil, e.Nonce, e.Ciphertext, scope.dataInfo())
	if err != nil {
		return nil, ErrDenied
	}
	return plain, nil
}

func OpenEdge(scope Scope, e Envelope, keys map[string]*ecdh.PrivateKey) ([]byte, error) {
	dek, err := UnwrapEdge(scope, e, keys)
	if err != nil {
		return nil, err
	}
	defer clear(dek)
	return OpenEdgeData(scope, e, dek)
}

func (e Envelope) Clone() Envelope {
	e.Nonce = append([]byte(nil), e.Nonce...)
	e.Ciphertext = append([]byte(nil), e.Ciphertext...)
	e.WrappedKey = append([]byte(nil), e.WrappedKey...)
	recipients := make([]Recipient, len(e.Recipients))
	for i, recipient := range e.Recipients {
		recipients[i] = Recipient{KeyID: recipient.KeyID, EDK: append([]byte(nil), recipient.EDK...)}
	}
	e.Recipients = recipients
	return e
}
