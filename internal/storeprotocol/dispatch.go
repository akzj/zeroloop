package storeprotocol

import (
	"context"

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

var ErrFenced = enrollmentprotocol.ErrFenced

// Dispatch is the storage contract beneath authenticated, authorized routes.
// An attached connection replaces any older connection for its executor.
// Claim is an irreversible dispatch reservation: no transition goes back to
// Pending. Responses on a newer connection may settle the same old dispatch,
// but can never get a second reservation for it. Callers must not send a claim
// that failed or returned an uncertain outcome.
type Dispatch interface {
	Attach(ctx context.Context, executorID, centerID string) (Session, error)
	Detach(ctx context.Context, session Session) error
	Expire(ctx context.Context) (int, error)
	Submit(ctx context.Context, spec JobSpec) (Job, error)
	Job(ctx context.Context, id string) (Job, error)
	PendingFor(ctx context.Context, session Session, limit int) ([]Job, error)
	Claim(ctx context.Context, session Session, jobID, dispatchID string) (Job, error)
	CheckOffer(ctx context.Context, session Session, jobID, dispatchID string) error
	Acknowledge(ctx context.Context, session Session, jobID, dispatchID string) (Job, error)
	MarkUnknown(ctx context.Context, session Session, jobID, dispatchID string) (Job, error)
	Finish(ctx context.Context, session Session, jobID, dispatchID string, result Result) (Job, error)
}
