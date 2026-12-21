package centerstore

import (
	"context"
	"errors"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

var ErrFenced = errors.New("executor connection fenced")

type Session struct {
	ExecutorID string `json:"executor_id"`
	CenterID   string `json:"center_id"`
	Epoch      uint64 `json:"epoch"`
	Closed     bool   `json:"closed,omitempty"`
}

type JobState string

const (
	Pending       JobState = "pending"
	Claimed       JobState = "claimed"
	Accepted      JobState = "accepted"
	ResultUnknown JobState = "result_unknown"
	Finished      JobState = "finished"
	Cancelled     JobState = "cancelled"
)

// JobSpec contains routing metadata and an opaque immutable content reference,
// not a script. The same job ID may be submitted again only with the same spec.
type JobSpec struct {
	ID            string               `json:"id"`
	ExecutorID    string               `json:"executor_id"`
	ContentRef    string               `json:"content_ref"`
	Authorization centerpolicy.Request `json:"authorization,omitzero"`
	SourceEventID string               `json:"source_event_id,omitempty"`
}

type Result struct {
	ExitCode int    `json:"exit_code"`
	LogsRef  string `json:"logs_ref,omitempty"`
}

type Job struct {
	Spec                JobSpec   `json:"spec"`
	State               JobState  `json:"state"`
	DispatchID          string    `json:"dispatch_id,omitempty"`
	IssuedTo            Session   `json:"issued_to"`
	Result              Result    `json:"result"`
	Deadline            time.Time `json:"deadline,omitempty"`
	CancelRequested     bool      `json:"cancel_requested,omitempty"`
	OutputBytes         int       `json:"output_bytes,omitempty"`
	CompletionDelivered bool      `json:"completion_delivered,omitempty"`
}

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
