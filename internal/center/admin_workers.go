package center

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
)

// Worker IDs must match SPIFFE node identifiers used by centeridentity.
var workerNodeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

type workerCreateBody struct {
	ID string `json:"id"`
}

type workerCreateResponse struct {
	ID             string `json:"id"`
	CertificatePEM string `json:"certificate_pem"`
	KeyPEM         string `json:"key_pem"`
	SignKeyPEM     string `json:"sign_key_pem"`
}

// adminCreateWorkerHandler is a development provisioning path: generate a
// Worker key, issue a leaf with the enrollment LocalCA, register the pubkey
// hash, bind a task-signing key, and return PEMs once. Requires EnrollmentCA
// == ExecutorCA trust for the Worker listener to admit the leaf.
func adminCreateWorkerHandler(web *centeroidc.Web, st *centerstoreunix.Client, ca *centerenroll.LocalCA) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		out.Header().Set("X-Content-Type-Options", "nosniff")
		if _, err := web.User(r); err != nil {
			http.Error(out, "login required", http.StatusUnauthorized)
			return
		}
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		if ca == nil {
			http.Error(out, "worker issuance unavailable", http.StatusServiceUnavailable)
			return
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 2048))
		dec.DisallowUnknownFields()
		var body workerCreateBody
		if dec.Decode(&body) != nil || !workerNodeID.MatchString(body.ID) {
			http.Error(out, "invalid worker", http.StatusBadRequest)
			return
		}
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			http.Error(out, "worker issuance unavailable", http.StatusServiceUnavailable)
			return
		}
		der, err := ca.IssueWorker(r.Context(), body.ID, pub)
		if err != nil {
			http.Error(out, "worker issuance unavailable", http.StatusServiceUnavailable)
			return
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			http.Error(out, "worker issuance unavailable", http.StatusServiceUnavailable)
			return
		}
		if _, err := st.RegisterWorker(r.Context(), body.ID, centeridentity.PublicKeyHash(leaf)); err != nil {
			switch {
			case errors.Is(err, centerstore.ErrConflict), errors.Is(err, centerstore.ErrInvalid):
				http.Error(out, "worker denied", http.StatusConflict)
			default:
				http.Error(out, "store unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		signPub, signKey, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			http.Error(out, "worker issuance unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := st.BindWorkerSignKey(r.Context(), body.ID, signPub); err != nil {
			http.Error(out, "store unavailable", http.StatusServiceUnavailable)
			return
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			http.Error(out, "worker issuance unavailable", http.StatusServiceUnavailable)
			return
		}
		signDER, err := x509.MarshalPKCS8PrivateKey(signKey)
		if err != nil {
			http.Error(out, "worker issuance unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(workerCreateResponse{
			ID:             body.ID,
			CertificatePEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			KeyPEM:         string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
			SignKeyPEM:     string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: signDER})),
		})
	})
}

type workerInviteBody struct {
	WorkerID  string `json:"worker_id"`
	ExpiresIn int    `json:"expires_in_seconds"`
}

func adminWorkerInviteHandler(web *centeroidc.Web, svc centerenroll.Service) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		out.Header().Set("X-Content-Type-Options", "nosniff")
		sub, err := web.User(r)
		if err != nil {
			http.Error(out, "login required", http.StatusUnauthorized)
			return
		}
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 2048))
		dec.DisallowUnknownFields()
		var body workerInviteBody
		if dec.Decode(&body) != nil || !workerNodeID.MatchString(body.WorkerID) || body.ExpiresIn < 1 || body.ExpiresIn > 900 {
			http.Error(out, "invalid invitation", http.StatusBadRequest)
			return
		}
		creds, err := svc.InviteWorker(r.Context(), sub.ID, body.WorkerID, time.Now().Add(time.Duration(body.ExpiresIn)*time.Second))
		if err != nil {
			if errors.Is(err, centerstore.ErrConflict) || errors.Is(err, centerstore.ErrInvalid) {
				http.Error(out, "invitation denied", http.StatusConflict)
				return
			}
			http.Error(out, "invitation unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(creds)
	})
}
