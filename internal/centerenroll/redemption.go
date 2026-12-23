package centerenroll

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

// RedemptionPath belongs to a dedicated enrollment listener, not the browser
// login or runtime Executor listener.
const RedemptionPath = "/v1/executor/enrollment/redeem"

// WorkerRedemptionPath is the Worker invite redeem route on the enrollment listener.
const WorkerRedemptionPath = "/v1/worker/enrollment/redeem"

// Allow the JSON/base64 representation of the 4096-byte CSR plus credentials.
const maxRedemptionBody = 8 << 10

type redemptionRequest struct {
	InvitationID string `json:"invitation_id"`
	Token        string `json:"token"`
	CSR          []byte `json:"csr_der"`
}

type workerRedemptionRequest struct {
	InvitationID  string `json:"invitation_id"`
	Token         string `json:"token"`
	CSR           []byte `json:"csr_der"`
	SignPublicKey []byte `json:"sign_public_key"` // raw ed25519 public key (32 bytes)
}

type redemptionResponse struct {
	Certificate []byte `json:"certificate_der"`
}

// RedemptionHandler exposes Executor and Worker invitation redemption only.
func (i Issuer) RedemptionHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		path := r.URL.EscapedPath()
		switch path {
		case RedemptionPath, WorkerRedemptionPath:
		default:
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(w, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "JSON required", http.StatusUnsupportedMediaType)
			return
		}
		if r.ContentLength > maxRedemptionBody {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		body := http.MaxBytesReader(w, r.Body, maxRedemptionBody)
		defer body.Close()
		dec := json.NewDecoder(body)
		dec.DisallowUnknownFields()
		var cert []byte
		if path == WorkerRedemptionPath {
			var req workerRedemptionRequest
			err = dec.Decode(&req)
			if err == nil {
				err = requireEOF(dec)
			}
			if err != nil {
				writeRedemptionDecodeError(w, err)
				return
			}
			cert, err = i.IssueWorker(r.Context(), Credentials{ID: req.InvitationID, Token: req.Token}, req.CSR, req.SignPublicKey)
		} else {
			var req redemptionRequest
			err = dec.Decode(&req)
			if err == nil {
				err = requireEOF(dec)
			}
			if err != nil {
				writeRedemptionDecodeError(w, err)
				return
			}
			cert, err = i.Issue(r.Context(), Credentials{ID: req.InvitationID, Token: req.Token}, req.CSR)
		}
		if err != nil {
			switch {
			case errors.Is(err, enrollmentprotocol.ErrInvalid), errors.Is(err, enrollmentprotocol.ErrNotFound),
				errors.Is(err, enrollmentprotocol.ErrFenced), errors.Is(err, enrollmentprotocol.ErrConflict),
				errors.Is(err, centeridentity.ErrDenied):
				http.Error(w, "enrollment denied", http.StatusForbidden)
			default:
				http.Error(w, "enrollment unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(redemptionResponse{Certificate: cert})
	})
}

func requireEOF(dec *json.Decoder) error {
	switch err := dec.Decode(new(any)); err {
	case nil:
		return errors.New("trailing JSON")
	case io.EOF:
		return nil
	default:
		return err
	}
}

func writeRedemptionDecodeError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "invalid enrollment request", http.StatusBadRequest)
}
