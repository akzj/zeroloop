package centeridentity

import "context"

type NodeRouteState string

const (
	RouteActive       NodeRouteState = "active"
	RouteRevoked      NodeRouteState = "revoked"
	RouteDeregistered NodeRouteState = "deregistered"
)

// NodeRoute contains public metadata for Center's local scheduling view.
// Current admission still requires a live Binding lookup.
type NodeRoute struct {
	Role          Role           `json:"role"`
	ID            string         `json:"id"`
	State         NodeRouteState `json:"state"`
	ExecutorName  string         `json:"executor_name,omitempty"`
	WorkerTLSHash []byte         `json:"worker_tls_hash,omitempty"`
	WorkerSignKey []byte         `json:"worker_sign_key,omitempty"`
}

const RouteChangePageSize = 64

type RouteChange struct {
	Sequence uint64    `json:"sequence"`
	Node     NodeRoute `json:"node"`
}

type NodeRouteSource interface {
	NodeRouteChanges(context.Context, uint64) ([]RouteChange, error)
}
