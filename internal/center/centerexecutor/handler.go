// Package centerexecutor serves authenticated Executor dispatch sessions.
package centerexecutor

import (
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/transport/websocket"
)

type Handler struct {
	Monitor           *centeridentity.Monitor
	SubscribeCancel   func(string) (<-chan struct{}, func())
	Identity          *centeridentity.Authenticator
	Scheduler         centerschedule.Scheduler
	ReconcileInterval time.Duration
	Subscribe         func(string) (<-chan struct{}, func())
}

// Mount only on the Executor TLS listener configured with that role's private
// roots and RequireAndVerifyClientCert, not the Web UI or Worker listener.
func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != centerprotocol.ExecutorPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	if h.Identity == nil || h.Scheduler.Store == nil || h.ReconcileInterval <= 0 {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.TLS == nil {
		http.Error(w, "node TLS required", http.StatusUnauthorized)
		return
	}
	principal, err := h.Identity.Verify(r.Context(), *r.TLS)
	if err != nil || principal.Node().Role != centeridentity.Executor {
		http.Error(w, "node not admitted", http.StatusForbidden)
		return
	}
	ws, name, err := websocket.Accept(w, r, centerprotocol.ExecutorReplyLimit, centerprotocol.ExecutorParallelSubprotocol, centerprotocol.ExecutorParallelV2, centerprotocol.ExecutorParallelV1, centerprotocol.ExecutorDrainSubprotocol, centerprotocol.ExecutorSubprotocol)
	if err != nil {
		return
	}
	slots := centerprotocol.ExecutorCapacity(name)
	_ = h.serveChannel(r.Context(), principal, ws, name != centerprotocol.ExecutorSubprotocol, slots)
}
