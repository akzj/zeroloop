package center

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type workerSignPubStore interface {
	WorkerSignKey(ctx context.Context, id string) (ed25519.PublicKey, error)
}

func mountExecutorSignPub(m *http.ServeMux, identity *centeridentity.Authenticator, st workerSignPubStore) {
	m.Handle("GET /v1/workers/{id}/sign-pub", executorSignPubHandler(identity, st))
}

func executorSignPubHandler(identity *centeridentity.Authenticator, st workerSignPubStore) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		principal, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil || principal.Node().Role != centeridentity.Executor {
			http.Error(out, "node not admitted", http.StatusForbidden)
			return
		}
		id := r.PathValue("id")
		if id == "" {
			http.NotFound(out, r)
			return
		}
		pub, err := st.WorkerSignKey(r.Context(), id)
		if err != nil {
			if errors.Is(err, storeprotocol.ErrNotFound) || errors.Is(err, storeprotocol.ErrInvalid) {
				http.NotFound(out, r)
				return
			}
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		spki, err := x509.MarshalPKIXPublicKey(ed25519.PublicKey(pub))
		if err != nil {
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/x-pem-file")
		_ = pem.Encode(out, &pem.Block{Type: "PUBLIC KEY", Bytes: spki})
	})
}
