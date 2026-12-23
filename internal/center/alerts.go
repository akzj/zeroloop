package center

import (
	"encoding/json"
	"net/http"

	"github.com/akzj/zeroloop/internal/center/centeralert"
	"github.com/akzj/zeroloop/internal/centeroidc"
)

func adminAlertsHandler(web *centeroidc.Web, log *centeralert.Log) http.Handler {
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
		rows, err := log.Recent(r.Context(), 100)
		if err != nil {
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if rows == nil {
			rows = []centeralert.Event{}
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(rows)
	})
}
