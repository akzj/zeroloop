// Package centertask defines Worker-signed task payloads. Center forwards the
// opaque bytes and must not mint or alter the signature.
package centertask

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
)

var (
	ErrInvalid = errors.New("invalid task signature")
	ErrExpired = errors.New("task signature expired")
	ErrReplay  = errors.New("task replay rejected")
)

// Payload is the exact byte layout that Workers sign. Center must not rebuild
// it from mutable JSON wrappers.
type Payload struct {
	TimeoutSec  int
	WorkerID    string
	Purpose     string
	Version     string
	ContentHash [32]byte
	ParamsHash  [32]byte
	Permission  string
	TargetID    string
	JobID       string
	ExpiresAt   time.Time
}

func (p Payload) Canonical() ([]byte, error) {
	if !centeridentity.ValidNodeID(p.WorkerID) || p.Purpose == "" || p.Version == "" || p.Permission == "" || p.TargetID == "" || p.JobID == "" || p.ExpiresAt.IsZero() {
		return nil, ErrInvalid
	}
	if p.TimeoutSec < 0 || p.TimeoutSec > 7200 {
		return nil, ErrInvalid
	}
	var b []byte
	appendStr := func(s string) {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(s)))
		b = append(b, n[:]...)
		b = append(b, s...)
	}
	appendStr(p.WorkerID)
	appendStr(p.Purpose)
	appendStr(p.Version)
	b = append(b, p.ContentHash[:]...)
	b = append(b, p.ParamsHash[:]...)
	appendStr(p.Permission)
	appendStr(p.TargetID)
	appendStr(p.JobID)
	var exp [8]byte
	binary.BigEndian.PutUint64(exp[:], uint64(p.ExpiresAt.UTC().Unix()))
	b = append(b, exp[:]...)
	if p.TimeoutSec != 0 {
		b = binary.BigEndian.AppendUint32(b, uint32(p.TimeoutSec))
	}
	return b, nil
}

// FileParamsHash binds the execution class to the signed envelope without
// exposing the encrypted path or changing the canonical shell-v1 encoding.
func FileParamsHash() [32]byte { return HashContent([]byte("zeroloop/file-operation/v1")) }

func HashContent(raw []byte) [32]byte { return sha256.Sum256(raw) }

func Sign(key ed25519.PrivateKey, p Payload) ([]byte, error) {
	canon, err := p.Canonical()
	if err != nil {
		return nil, err
	}
	if len(key) != ed25519.PrivateKeySize {
		return nil, ErrInvalid
	}
	return ed25519.Sign(key, canon), nil
}

// Verify checks the Worker signature against an independent trust key. It does
// not consult Center. replay.Seen must be recorded before Executor start.
func Verify(pub ed25519.PublicKey, p Payload, sig []byte, now time.Time, replay ReplayGuard) error {
	canon, err := p.Canonical()
	if err != nil {
		return err
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, canon, sig) {
		return ErrInvalid
	}
	if !now.Before(p.ExpiresAt) {
		return ErrExpired
	}
	if replay != nil {
		if err := replay.Reserve(p.JobID, p.ExpiresAt); err != nil {
			return err
		}
	}
	return nil
}

// ReplayGuard records job IDs before launch. Implementations must survive
// process restart for the signature validity window.
type ReplayGuard interface {
	Reserve(jobID string, until time.Time) error
}

type MemoryReplay struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func NewMemoryReplay() *MemoryReplay { return &MemoryReplay{seen: map[string]time.Time{}} }

func (m *MemoryReplay) Reserve(jobID string, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if jobID == "" || until.IsZero() {
		return ErrInvalid
	}
	now := time.Now()
	for id, exp := range m.seen {
		if !now.Before(exp) {
			delete(m.seen, id)
		}
	}
	if _, ok := m.seen[jobID]; ok {
		return ErrReplay
	}
	m.seen[jobID] = until
	return nil
}
