package centerprotocol

import (
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
)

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
	FileOperation bool                 `json:"file_operation,omitempty"`
	TimeoutSec    int                  `json:"timeout_sec,omitempty"`
	ID            string               `json:"id"`
	ExecutorID    string               `json:"executor_id"`
	ContentRef    string               `json:"content_ref"`
	Authorization centerpolicy.Request `json:"authorization,omitzero"`
	WorkerID      string               `json:"worker_id,omitempty"`
	ContentHash   string               `json:"content_hash,omitempty"`
	SourceEventID string               `json:"source_event_id,omitempty"`
}

type Result struct {
	// Transport only. Store separates telemetry before comparing receipts.
	Trace     ExecutorTrace `json:"trace,omitzero"`
	TimedOut  bool          `json:"timed_out,omitempty"`
	Cancelled bool          `json:"cancelled,omitempty"`
	ExitCode  int           `json:"exit_code"`
	LogsRef   string        `json:"logs_ref,omitempty"`
}

type Job struct {
	QueuedAt            time.Time `json:"queued_at,omitzero"`
	ClaimedAt           time.Time `json:"claimed_at,omitzero"`
	Trace               JobTrace  `json:"trace,omitzero"`
	ExecutorEnvironment string    `json:"executor_environment,omitempty"`
	Spec                JobSpec   `json:"spec"`
	State               JobState  `json:"state"`
	DispatchID          string    `json:"dispatch_id,omitempty"`
	IssuedTo            Session   `json:"issued_to"`
	Result              Result    `json:"result"`
	Deadline            time.Time `json:"deadline,omitempty"`
	StartBy             time.Time `json:"start_by,omitzero"`
	CancelRequested     bool      `json:"cancel_requested,omitempty"`
	OutputBytes         int       `json:"output_bytes,omitempty"`
}

type JobPage struct {
	Jobs []Job  `json:"jobs"`
	Next string `json:"next,omitempty"`
}

type JobScope struct {
	User        centerpolicy.Subject `json:"user"`
	WorkspaceID string               `json:"workspace_id"`
	AgentID     string               `json:"agent_id"`
	ExecutorID  string               `json:"executor_id,omitempty"`
	PeerDepth   int                  `json:"peer_depth,omitempty"`
}

func (s JobScope) Owns(job Job) bool {
	a := job.Spec.Authorization
	return a.User == s.User && a.WorkspaceID == s.WorkspaceID && a.AgentID == s.AgentID &&
		(s.ExecutorID == "" || s.ExecutorID == job.Spec.ExecutorID)
}

type AvailableExecutor struct {
	Environment string               `json:"environment,omitempty"`
	Purpose     string               `json:"purpose,omitempty"`
	ExpiresAt   map[string]time.Time `json:"expires_at,omitempty"`
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Online      bool                 `json:"online"`
	Operations  []string             `json:"operations"`
}

const MaxJobOutput = 64 << 10

type JobOutputUpdate struct {
	ExecutorID string
	JobID      string
	DispatchID string
	Size       int
	Envelope   centersecret.Envelope
}

const MaxJobWaitMS = 1500

// JobWait describes the last snapshot seen by a Worker. It grants no access.
type JobWait struct {
	WaitMS      int64    `json:"wait_ms,omitempty"`
	AfterState  JobState `json:"after_state,omitempty"`
	AfterBytes  int      `json:"after_bytes,omitempty"`
	AfterCancel bool     `json:"after_cancel,omitempty"`
}

func (w JobWait) Unchanged(j Job) bool {
	active := j.State == Pending || j.State == Claimed || j.State == Accepted
	return active && w.WaitMS > 0 && w.AfterState == j.State &&
		w.AfterBytes == j.OutputBytes && w.AfterCancel == j.CancelRequested
}

type JobRead struct {
	Job    Job                    `json:"job"`
	Output *centersecret.Envelope `json:"output,omitempty"`
}
