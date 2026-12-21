package centerenroll

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerstore"
)

// RedemptionPath belongs to a dedicated enrollment listener, not the browser
// login or runtime Executor listener.
const RedemptionPath = "/v1/executor/enrollment/redeem"

// Allow the JSON/base64 representation of the 4096-byte CSR plus credentials.
const maxRedemptionBody = 8 << 10

type redemptionRequest struct {
	InvitationID string `json:"invitation_id"`
	Token        string `json:"token"`
	CSR          []byte `json:"csr_der"`
}

type redemptionResponse struct {
	Certificate []byte `json:"certificate_der"`
}

// RedemptionHandler exposes only invitation redemption, not administration or
// a direct signing API. The HTTP server must terminate TLS itself and enforce
// read/write deadlines. This adapter installs no listener or logging middleware.
func (i Issuer) RedemptionHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.EscapedPath() != RedemptionPath {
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
		var req redemptionRequest
		err = dec.Decode(&req)
		if err == nil {
			switch tail := dec.Decode(new(any)); tail {
			case nil:
				err = errors.New("trailing JSON")
			case io.EOF:
			default:
				err = tail
			}
		}
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid enrollment request", http.StatusBadRequest)
			return
		}
		cert, err := i.Issue(r.Context(), Credentials{ID: req.InvitationID, Token: req.Token}, req.CSR)
		if err != nil {
			// Do not disclose whether an invitation exists, which key owns it,
			// or what the signer/Store reported.
			switch {
			case errors.Is(err, centerstore.ErrInvalid), errors.Is(err, centerstore.ErrNotFound),
				errors.Is(err, centerstore.ErrFenced), errors.Is(err, centerstore.ErrConflict),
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
