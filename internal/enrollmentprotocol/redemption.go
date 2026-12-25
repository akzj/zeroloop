package enrollmentprotocol

// RedemptionPath belongs to a dedicated enrollment listener, not the browser
// login or runtime Executor listener.
const RedemptionPath = "/v1/executor/enrollment/redeem"

// WorkerRedemptionPath is the Worker invite redeem route on the enrollment listener.
const WorkerRedemptionPath = "/v1/worker/enrollment/redeem"

const ExecutorRenewalPath = "/v1/executor/enrollment/renew"
const WorkerRenewalPath = "/v1/worker/enrollment/renew"

type RenewalRequest struct {
	CSR []byte `json:"csr_der"`
}

type RedemptionRequest struct {
	InvitationID string `json:"invitation_id"`
	Token        string `json:"token"`
	CSR          []byte `json:"csr_der"`
}

type WorkerRedemptionRequest struct {
	InvitationID  string `json:"invitation_id"`
	Token         string `json:"token"`
	CSR           []byte `json:"csr_der"`
	SignPublicKey []byte `json:"sign_public_key"` // raw ed25519 public key (32 bytes)
}

type RedemptionResponse struct {
	Certificate []byte `json:"certificate_der"`
}
