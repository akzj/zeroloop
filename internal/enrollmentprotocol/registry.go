package enrollmentprotocol

import (
	"context"
	"errors"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
)

var (
	ErrInvalid     = errors.New("invalid registry request")
	ErrConflict    = errors.New("registry conflict")
	ErrNotFound    = errors.New("registry record not found")
	ErrUnavailable = errors.New("registry unavailable")
	ErrFenced      = errors.New("operation fenced")
)

type ExecutorState string

const (
	Active       ExecutorState = "active"
	Revoked      ExecutorState = "revoked"
	Deregistered ExecutorState = "deregistered"
)

type Executor struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	State ExecutorState `json:"state"`
}

type WorkerState string

const (
	WorkerActive  WorkerState = "active"
	WorkerRevoked WorkerState = "revoked"
)

type Worker struct {
	ID    string      `json:"id"`
	State WorkerState `json:"state"`
}

type InvitationSpec struct {
	ID, ExecutorID, Name string
	TokenHash            [32]byte
	ExpiresAt            time.Time
}

type WorkerInvitationSpec struct {
	ID, WorkerID string
	TokenHash    [32]byte
	ExpiresAt    time.Time
}

// Registry is the Enrollment application's persistence contract.
type Registry interface {
	CreateExecutorInvite(context.Context, string, InvitationSpec) error
	RedeemExecutorInvite(context.Context, string, [32]byte, [32]byte) (Executor, error)
	PublishExecutorCertificate(context.Context, string, [32]byte, [32]byte, []byte) ([]byte, error)
	centeridentity.Registry
}

// ImportedNode is the offline handoff of an existing identity binding.
type ImportedNode struct {
	Route   centeridentity.NodeRoute
	TLSHash [32]byte
}
