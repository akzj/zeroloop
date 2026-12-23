package center

import (
	"net"
	"net/http"
	"net/netip"

	"github.com/akzj/zeroloop/internal/center/centeralert"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/gin-gonic/gin"
)

func requireAdmin(web *centeroidc.Web, isAdmin func(centerpolicy.Subject) bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		sub, err := web.User(c.Request)
		if err != nil {
			c.Abort()
			http.Error(c.Writer, "login required", http.StatusUnauthorized)
			return
		}
		if !isAdmin(sub) {
			c.Abort()
			http.Error(c.Writer, "forbidden", http.StatusForbidden)
			return
		}
		c.Next()
	}
}

func ipPolicyMiddleware(policy centerpolicy.IPPolicy, alerts *centeralert.Log) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			addr, err := netip.ParseAddr(host)
			action := centerpolicy.IPAlert
			if err == nil {
				action = policy.Evaluate(addr)
			}
			// Record reject/suspend always; alert only when a policy is configured
			// so unknown peers are noteworthy. Never revoke identity from IP alone.
			if alerts != nil && (action == centerpolicy.IPReject || action == centerpolicy.IPSuspend ||
				(action == centerpolicy.IPAlert && len(policy.Rules) > 0)) {
				_ = alerts.Append(r.Context(), host, action, r.URL.Path, "")
			}
			if action == centerpolicy.IPReject {
				http.Error(out, "forbidden", http.StatusForbidden)
				return
			}
			// suspend is recorded only; dispatch fencing stays on explicit revoke paths.
			next.ServeHTTP(out, r)
		})
	}
}
