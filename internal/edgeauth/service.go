package edgeauth

import (
	"net/http"
	"strings"

	"github.com/akzj/zeroloop/internal/centerservicetls"
)

// ServiceHandler applies the private Enrollment protocol's per-peer permissions.
func ServiceHandler(routes http.Handler, roles map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch roles[centerservicetls.PeerID(r)] {
		case "center":
			switch r.URL.Path {
			case NodeRoutesPath, "/internal/node-binding", ChallengePath, BindPath, SubmitPath, CollectPath:
				routes.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(r.URL.Path, StatusPath) {
				routes.ServeHTTP(w, r)
				return
			}
		case "key-service":
			if r.URL.Path == "/internal/node-binding" {
				routes.ServeHTTP(w, r)
				return
			}
		}
		http.NotFound(w, r)
	})
}
