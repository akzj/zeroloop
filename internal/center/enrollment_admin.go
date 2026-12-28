package center

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/servicehttp"
)

// Requests use a fixed path and a fresh header set, never the browser's
// cookies, query string, or claimed actor. The router also requires admin.
func enrollmentAdmin(c config, web *centeroidc.Web, path string) http.HandlerFunc {
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: servicehttp.NoRedirect, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", c.EnrollmentAdminSocket)
	}}}
	return func(w http.ResponseWriter, r *http.Request) {
		actor, err := web.User(r)
		if err != nil || !c.isAdmin(actor) || (r.Method == http.MethodPost && r.Header.Get("Origin") != c.WebOrigin) {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		if c.EnrollmentAdminSocket == "" {
			http.Error(w, "Configure enrollment_admin_socket on Center and CenterAdminSocket on Enrollment.", http.StatusServiceUnavailable)
			return
		}
		var body io.Reader
		if r.Method == http.MethodPost {
			body = http.MaxBytesReader(w, r.Body, 8192)
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, "http://enrollment"+path, body)
		if err != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		data, _ := json.Marshal(actor)
		req.Header.Set("X-ZeroLoop-Actor", base64.RawURLEncoding.EncodeToString(data))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := client.Do(req)
		if err != nil {
			http.Error(w, "Enrollment API unavailable", 502)
			return
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			http.Error(w, "Enrollment request rejected", res.StatusCode)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
		if err != nil || !json.Valid(raw) {
			http.Error(w, "Invalid enrollment response", 502)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(raw)
	}
}
