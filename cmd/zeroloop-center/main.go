// zeroloop-center is an explicitly local development host. It serves browser
// login, Executor enrollment redemption, and a restricted Executor protocol.
// It does not run models or shells.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/cmd/zeroloop-center/ui"
	"github.com/akzj/zeroloop/internal/centeralert"
	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centerexecutor"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centernotifyunix"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centeroidc/statewire"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerschedule"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
	"github.com/akzj/zeroloop/internal/centerworker"
)

type listenerConfig struct {
	Address     string `json:"address"`
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
}
type config struct {
	CenterID        string         `json:"center_id"`
	StoreSocket     string         `json:"store_socket"`
	NotifySocket    string         `json:"notify_socket"`
	Web             listenerConfig `json:"web"`
	Executor        listenerConfig `json:"executor"`
	Enrollment      listenerConfig `json:"enrollment"`
	Worker          listenerConfig `json:"worker"`
	ExecutorCA      string         `json:"executor_ca"`
	ExecutorDomain  string         `json:"executor_domain"`
	EnrollmentCA    string         `json:"enrollment_ca"`
	EnrollmentCAKey string         `json:"enrollment_ca_key"`
	ViewerOrigin    string         `json:"viewer_origin,omitempty"`
	WebOrigin       string         `json:"web_origin"`
	OIDCIssuer      string         `json:"oidc_issuer"`
	OIDCClientID    string         `json:"oidc_client_id"`
	OIDCSecretEnv   string         `json:"oidc_client_secret_env"`
	Admins          []struct {
		Issuer string `json:"issuer"`
		ID     string `json:"id"`
	} `json:"admins"`
	IPRules []centerpolicy.IPRule `json:"ip_rules"`
}

func (c config) isAdmin(sub centerpolicy.Subject) bool {
	for _, a := range c.Admins {
		if a.Issuer == sub.Issuer && a.ID == sub.ID {
			return true
		}
	}
	return false
}

func main() {
	path := flag.String("config", "", "required local development configuration")
	webDir := flag.String("web-dir", "", "optional filesystem SPA directory; overrides the embedded UI")
	flag.Parse()
	if *path == "" || flag.NArg() != 0 {
		log.Fatal("-config is required; no positional arguments")
	}
	cfg, err := readConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, nil, *webDir); err != nil {
		log.Fatal(err)
	}
}

func readConfig(path string) (config, error) {
	var c config
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 65536 {
		return c, errors.New("invalid config file")
	}
	d := json.NewDecoder(io.LimitReader(f, 65536))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF {
		return c, errors.New("invalid center configuration")
	}
	return c, nil
}

func validate(c config) error {
	addrs := map[netip.AddrPort]bool{}
	for _, listener := range []struct {
		listenerConfig
		allowPrivate bool
	}{
		{c.Web, true},
		{c.Executor, false},
		{c.Enrollment, false},
		{c.Worker, false},
	} {
		endpoint, err := netip.ParseAddrPort(listener.Address)
		if err != nil || endpoint.Port() == 0 || listener.Certificate == "" || listener.Key == "" {
			return errors.New("dev Center requires four explicit numeric TLS endpoints with certificates")
		}
		addr := endpoint.Addr().Unmap()
		if !addr.IsLoopback() && !(listener.allowPrivate && addr.IsPrivate()) {
			return errors.New("dev Center Web requires a private or loopback IP; node and enrollment listeners require loopback")
		}
		key := netip.AddrPortFrom(addr, endpoint.Port())
		if addrs[key] {
			return errors.New("incomplete or overlapping Center configuration")
		}
		addrs[key] = true
	}
	if c.ViewerOrigin != "" {
		viewer, err := url.Parse(c.ViewerOrigin)
		center, centerErr := url.Parse(c.WebOrigin)
		if err != nil || centerErr != nil || viewer.Scheme != "https" || viewer.Hostname() == "" ||
			strings.EqualFold(strings.TrimSuffix(viewer.Hostname(), "."), strings.TrimSuffix(center.Hostname(), ".")) ||
			viewer.User != nil || viewer.Path != "" || viewer.RawQuery != "" || viewer.ForceQuery || viewer.Fragment != "" {
			return errors.New("Viewer requires a separate HTTPS hostname")
		}
	}
	u, err := url.Parse(c.WebOrigin)
	if err != nil || u.Host != c.Web.Address || c.StoreSocket == "" || c.CenterID == "" ||
		c.ExecutorCA == "" || c.EnrollmentCA == "" || c.EnrollmentCAKey == "" || c.OIDCSecretEnv == "" || c.ExecutorDomain == "" {
		return errors.New("incomplete or overlapping Center configuration")
	}
	return nil
}

func run(ctx context.Context, c config, idpClient *http.Client, webDir string) error {
	if err := validate(c); err != nil {
		return err
	}
	secret := os.Getenv(c.OIDCSecretEnv)
	if secret == "" {
		return errors.New("OIDC client credential unavailable")
	}
	webCert, err := tls.LoadX509KeyPair(c.Web.Certificate, c.Web.Key)
	if err != nil {
		return err
	}
	nodeCert, err := tls.LoadX509KeyPair(c.Executor.Certificate, c.Executor.Key)
	if err != nil {
		return err
	}
	enrollCert, err := tls.LoadX509KeyPair(c.Enrollment.Certificate, c.Enrollment.Key)
	if err != nil {
		return err
	}
	workerCert, err := tls.LoadX509KeyPair(c.Worker.Certificate, c.Worker.Key)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	pem, err := os.ReadFile(c.ExecutorCA)
	if err != nil {
		return err
	}
	if !roots.AppendCertsFromPEM(pem) {
		return errors.New("no Executor CA certificates")
	}
	localCA, enrollRoots, err := centerenroll.LoadLocalCA(c.EnrollmentCA, c.EnrollmentCAKey, c.ExecutorDomain)
	if err != nil {
		return err
	}
	st := centerstoreunix.NewClient(c.StoreSocket)
	defer st.CloseIdleConnections()
	if _, err := st.Expire(ctx); err != nil {
		return err
	}
	states := statewire.NewClient(c.StoreSocket)
	defer states.CloseIdleConnections()
	login, err := centeroidc.New(ctx, centeroidc.Config{Issuer: c.OIDCIssuer, ClientID: c.OIDCClientID, ClientSecret: secret, RedirectURL: c.WebOrigin + "/auth/callback"}, states, idpClient)
	if err != nil {
		return err
	}
	web, err := centeroidc.NewWeb(login, states, c.WebOrigin, http.SameSiteLaxMode)
	if err != nil {
		return err
	}
	identity, err := centeridentity.New(st, centeridentity.Executor, c.ExecutorDomain)
	if err != nil {
		return err
	}
	workerIdentity, err := centeridentity.New(st, centeridentity.Worker, c.ExecutorDomain)
	if err != nil {
		return err
	}
	scheduler := centerschedule.Scheduler{CenterID: c.CenterID, Store: st, Authority: st}
	executor := centerexecutor.Handler{Identity: identity, Scheduler: scheduler, ReconcileInterval: time.Second}
	if c.NotifySocket != "" {
		n := centernotifyunix.NewClient(c.NotifySocket)
		defer n.CloseIdleConnections()
		executor.WatchHints = n.Watch
	}
	workers := &centerworker.Hub{Identity: workerIdentity}
	workers.Relay = func(connCtx context.Context, worker string) {
		relayCtx, cancel := context.WithCancel(connCtx)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		relayChat(relayCtx, st, workers, worker)
	}
	stateBroker := &agentStateBroker{}
	workerRoutes := http.NewServeMux()
	workerRoutes.HandleFunc("POST /v1/agent-state", receiveAgentState(workerIdentity, st, stateBroker))
	workerRoutes.Handle("POST /v1/jobs", jobSubmitHandler(workerIdentity, scheduler, st, st, st.ResolveAgentScope))
	workerRoutes.Handle("POST /v1/agent-tools/{action}", agentToolsHandler(workerIdentity, st))
	workerRoutes.Handle("POST /v1/agent-tools/history", recordToolCallHandler(workerIdentity, st))
	workerRoutes.Handle("/", workers)
	executorRoutes := http.NewServeMux()
	mountExecutorJobs(executorRoutes, identity, st, st, st)
	executorTools := executorJobToolHandler(identity, st)
	executorRoutes.Handle("POST /v1/jobs/{id}/{action}", executorTools)
	mountExecutorSignPub(executorRoutes, identity, st)
	executorRoutes.Handle("/", executor)
	enrollment := centerenroll.Issuer{
		Enrollment:  centerenroll.Service{Store: st},
		Signer:      localCA,
		Roots:       enrollRoots,
		TrustDomain: c.ExecutorDomain,
	}
	stateDir := filepath.Dir(c.StoreSocket)
	alerts, err := centeralert.Open(filepath.Join(stateDir, "alerts.json"))
	if err != nil {
		return err
	}
	webRoutes := http.NewServeMux()
	webRoutes.Handle("/auth/", web.Routes())
	webRoutes.HandleFunc("GET /v1/session", func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		sub, err := web.User(r)
		if err != nil {
			http.Error(out, "login required", http.StatusUnauthorized)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(sub)
	})
	admin := func(h http.Handler) http.Handler { return requireAdmin(web, c.isAdmin, h) }
	webRoutes.Handle("POST /v1/admin/executor/invites", admin(adminInviteHandler(web, enrollment.Enrollment)))
	webRoutes.Handle("POST /v1/admin/policy", admin(adminPolicyHandler(web, st)))
	webRoutes.Handle("POST /v1/admin/workers", admin(adminCreateWorkerHandler(web, st, localCA)))
	webRoutes.Handle("POST /v1/admin/worker/invites", admin(adminWorkerInviteHandler(web, enrollment.Enrollment)))
	webRoutes.Handle("GET /v1/admin/alerts", admin(adminAlertsHandler(web, alerts)))
	mountJobsWebAPI(webRoutes, web, st, c.ViewerOrigin)
	mountChatAPI(webRoutes, web, st)
	webRoutes.HandleFunc("GET /v1/agent-state", streamAgentState(web, stateBroker))
	webRoutes.HandleFunc("GET /v1/workspaces/{ws}/context-usage", workspaceContextHandler(web, st, workers))
	spa, err := newSPA(ui.Dist, webDir, func(r *http.Request) bool {
		_, err := web.User(r)
		return err == nil
	})
	if err != nil {
		return err
	}
	webRoutes.Handle("/", spa)
	webTLS := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{webCert}}
	nodeTLS := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{nodeCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, SessionTicketsDisabled: true}
	enrollTLS := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{enrollCert}}
	workerTLS := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{workerCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, SessionTicketsDisabled: true}
	ipGate := ipPolicyMiddleware(centerpolicy.IPPolicy{Rules: c.IPRules}, alerts)
	return serve(ctx, []endpoint{
		{c.Web.Address, webTLS, webRoutes},
		{c.Executor.Address, nodeTLS, ipGate(executorRoutes)},
		{c.Enrollment.Address, enrollTLS, enrollment.RedemptionHandler()},
		{c.Worker.Address, workerTLS, ipGate(workerRoutes)},
	}, scheduler)
}

type endpoint struct {
	addr string
	tls  *tls.Config
	h    http.Handler
}

func serve(parent context.Context, ends []endpoint, s centerschedule.Scheduler) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	netCfg := net.ListenConfig{}
	servers := make([]*http.Server, 0, len(ends))
	done := make(chan error, len(ends)+1)
	for _, e := range ends {
		ln, err := netCfg.Listen(ctx, "tcp", e.addr)
		if err != nil {
			return err
		}
		defer ln.Close()
		srv := &http.Server{
			Handler:           e.h,
			TLSConfig:         e.tls,
			ReadHeaderTimeout: 3 * time.Second,
			IdleTimeout:       30 * time.Second,
			MaxHeaderBytes:    8192,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
		servers = append(servers, srv)
		go func(l net.Listener, s *http.Server) { done <- s.ServeTLS(l, "", "") }(ln, srv)
	}
	defer func() {
		for _, srv := range servers {
			_ = srv.Close()
		}
	}()
	go func() { done <- s.Sweep(ctx, time.Second) }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
}

type inviteBody struct {
	ExecutorID string `json:"executor_id"`
	Name       string `json:"name"`
	ExpiresIn  int    `json:"expires_in_seconds"`
}

func requireAdmin(web *centeroidc.Web, isAdmin func(centerpolicy.Subject) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		out.Header().Set("X-Content-Type-Options", "nosniff")
		sub, err := web.User(r)
		if err != nil {
			http.Error(out, "login required", http.StatusUnauthorized)
			return
		}
		if !isAdmin(sub) {
			http.Error(out, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(out, r)
	})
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

func adminInviteHandler(web *centeroidc.Web, svc centerenroll.Service) http.Handler {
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
		var body inviteBody
		if dec.Decode(&body) != nil || body.ExecutorID == "" || body.Name == "" || body.ExpiresIn < 1 || body.ExpiresIn > 900 {
			http.Error(out, "invalid invitation", http.StatusBadRequest)
			return
		}
		creds, err := svc.Create(r.Context(), sub.ID, centerstore.InvitationSpec{
			ExecutorID: body.ExecutorID,
			Name:       body.Name,
			ExpiresAt:  time.Now().Add(time.Duration(body.ExpiresIn) * time.Second),
		})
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

type policyBody struct {
	Previous uint64              `json:"previous"`
	Grants   []centerstore.Grant `json:"grants"`
}

func adminPolicyHandler(web *centeroidc.Web, st *centerstoreunix.Client) http.Handler {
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
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		dec.DisallowUnknownFields()
		var body policyBody
		if dec.Decode(&body) != nil {
			http.Error(out, "invalid policy", http.StatusBadRequest)
			return
		}
		rev, err := st.ReplacePolicy(r.Context(), body.Previous, body.Grants)
		if err != nil {
			switch {
			case errors.Is(err, centerstore.ErrConflict), errors.Is(err, centerstore.ErrFenced), errors.Is(err, centerstore.ErrInvalid):
				http.Error(out, "policy denied", http.StatusConflict)
			default:
				http.Error(out, "policy unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(map[string]uint64{"revision": rev})
	})
}
