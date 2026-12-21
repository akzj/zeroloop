// Package centerstore defines the authoritative state contract for Center.
package centerstore

import (
	"context"
	"errors"
	"time"
)

var (
	ErrInvalid     = errors.New("invalid center store request")
	ErrConflict    = errors.New("center store conflict")
	ErrNotFound    = errors.New("center store record not found")
	ErrUnavailable = errors.New("center store unavailable")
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

type AuditAction string

const (
	Registered       AuditAction = "executor.registered"
	AccessRevoked    AuditAction = "executor.revoked"
	RegistrationGone AuditAction = "executor.deregistered"
)

type AuditEvent struct {
	Sequence   uint64      `json:"sequence"`
	At         time.Time   `json:"at"`
	ActorID    string      `json:"actor_id"`
	Action     AuditAction `json:"action"`
	ExecutorID string      `json:"executor_id"`
}

// Registry is a storage contract, not an authentication or authorization API.
// The caller establishes ActorID and authorizes the action before invoking it.
// IDs are never reused; names are exclusive until deregistration. A successful
// mutation persists both the state transition and its append-only audit event.
// A repeated revoke or deregister of a node already in that state is a no-op.
// ResolveExecutor returns the current name holder, including a revoked holder;
// callers must require Active for any use. LookupExecutor includes tombstones.
// An unavailable mutation may have committed; callers reconcile by stable ID.
type Registry interface {
	RegisterExecutor(ctx context.Context, actorID, id, name string) (Executor, error)
	RevokeExecutor(ctx context.Context, actorID, id string) (Executor, error)
	DeregisterExecutor(ctx context.Context, actorID, id string) (Executor, error)
	LookupExecutor(ctx context.Context, id string) (Executor, error)
	ResolveExecutor(ctx context.Context, name string) (Executor, error)
	// AuditAfter returns increasing sequences strictly after the exclusive
	// cursor, with a caller-specified limit in [1, 1000].
	AuditAfter(ctx context.Context, cursor uint64, limit int) ([]AuditEvent, error)
}
