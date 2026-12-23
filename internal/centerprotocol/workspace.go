package centerprotocol

import "github.com/akzj/zeroloop/internal/centerpolicy"

// WorkspaceAccess is the current access scope, as determined by Store.
type WorkspaceAccess struct {
	Owner    centerpolicy.Subject `json:"owner"`
	WorkerID string               `json:"worker_id"`
}

type WorkspaceHandoff struct {
	WorkspaceID    string `json:"workspace_id"`
	PreviousWorker string `json:"previous_worker"`
	Worker         string `json:"worker"`
	Through        uint64 `json:"through_seq"`
}
