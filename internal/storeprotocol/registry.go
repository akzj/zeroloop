package storeprotocol

import (
	"context"

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

type WorkerState = enrollmentprotocol.WorkerState
type Worker = enrollmentprotocol.Worker

const (
	WorkerActive  = enrollmentprotocol.WorkerActive
	WorkerRevoked = enrollmentprotocol.WorkerRevoked
)

// Workers is the Store contract for Worker mTLS admission. Creation is trusted
// Unix/admin only (no invite redeem in this slice).
type Workers interface {
	RegisterWorker(ctx context.Context, id string, keyHash [32]byte) (Worker, error)
	RevokeWorker(ctx context.Context, id string) (Worker, error)
	LookupWorker(ctx context.Context, id string) (Worker, error)
}

type InvitationSpec = enrollmentprotocol.InvitationSpec

// Enrollment is the Store boundary, not the registration endpoint. The caller
// authorizes invite creation, generates a strong random token, and verifies CSR
// proof of possession before presenting its key hash to Redeem. The Store only
// receives a token digest. PublishExecutorCertificate returns only the first
// persisted certificate for the binding; a nil candidate reads it without writing.
type Enrollment = enrollmentprotocol.Registry

type WorkerInvitationSpec = enrollmentprotocol.WorkerInvitationSpec
