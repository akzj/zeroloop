package centertask

import (
	"encoding/json"
	"time"
)

const (
	VersionShellV1 = "shell-v1"
)

// Envelope is the opaque Worker-signed unit Center forwards without rebuilding
// Canonical bytes from mutable wrappers.
type Envelope struct {
	TimeoutSec  int       `json:"timeout_sec,omitempty"`
	WorkerID    string    `json:"worker_id"`
	Purpose     string    `json:"purpose"`
	Version     string    `json:"version"`
	ContentHash [32]byte  `json:"content_hash"`
	ParamsHash  [32]byte  `json:"params_hash"`
	Permission  string    `json:"permission"`
	TargetID    string    `json:"target_id"`
	JobID       string    `json:"job_id"`
	ExpiresAt   time.Time `json:"expires_at"`
	Signature   []byte    `json:"signature"`
}

func (e Envelope) Payload() Payload {
	return Payload{
		TimeoutSec: e.TimeoutSec, WorkerID: e.WorkerID, Purpose: e.Purpose, Version: e.Version,
		ContentHash: e.ContentHash, ParamsHash: e.ParamsHash,
		Permission: e.Permission, TargetID: e.TargetID, JobID: e.JobID,
		ExpiresAt: e.ExpiresAt,
	}
}

func NewEnvelope(p Payload, sig []byte) Envelope {
	return Envelope{
		TimeoutSec: p.TimeoutSec, WorkerID: p.WorkerID, Purpose: p.Purpose, Version: p.Version,
		ContentHash: p.ContentHash, ParamsHash: p.ParamsHash,
		Permission: p.Permission, TargetID: p.TargetID, JobID: p.JobID,
		ExpiresAt: p.ExpiresAt, Signature: append([]byte(nil), sig...),
	}
}

func MarshalEnvelope(e Envelope) ([]byte, error) {
	if len(e.Signature) == 0 {
		return nil, ErrInvalid
	}
	if _, err := e.Payload().Canonical(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

func UnmarshalEnvelope(raw []byte) (Envelope, error) {
	var e Envelope
	if json.Unmarshal(raw, &e) != nil || len(e.Signature) == 0 {
		return Envelope{}, ErrInvalid
	}
	if _, err := e.Payload().Canonical(); err != nil {
		return Envelope{}, err
	}
	return e, nil
}
