package centeridentity

type NodeRouteState string

const (
	RouteActive       NodeRouteState = "active"
	RouteRevoked      NodeRouteState = "revoked"
	RouteDeregistered NodeRouteState = "deregistered"
)

// NodeRoute records public metadata associated with certificate issuance.
type NodeRoute struct {
	Role          Role           `json:"role"`
	ID            string         `json:"id"`
	State         NodeRouteState `json:"state"`
	ExecutorName  string         `json:"executor_name,omitempty"`
	WorkerTLSHash []byte         `json:"worker_tls_hash,omitempty"`
	WorkerSignKey []byte         `json:"worker_sign_key,omitempty"`
}
