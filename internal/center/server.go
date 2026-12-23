package center

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/center/centeralert"
	"github.com/akzj/zeroloop/internal/center/centerexecutor"
	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/center/ui"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centernotifyunix"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centeroidc/statewire"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type listenerConfig struct {
	Address     string `json:"address"`
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
}
type config struct {
	StoreNetworkConfig      string         `json:"store_network_config"`
	EnrollmentNetworkConfig string         `json:"enrollment_network_config"`
	NotifyNetworkConfig     string         `json:"notify_network_config"`
	StateDirectory          string         `json:"state_directory"`
	CenterID                string         `json:"center_id"`
	StoreSocket             string         `json:"store_socket"`
	NotifySocket            string         `json:"notify_socket"`
	Web                     listenerConfig `json:"web"`
	Executor                listenerConfig `json:"executor"`
	Enrollment              listenerConfig `json:"enrollment"`
	Worker                  listenerConfig `json:"worker"`
	ExecutorCA              string         `json:"executor_ca"`
	ExecutorDomain          string         `json:"executor_domain"`
	EnrollmentSocket        string         `json:"enrollment_socket"`
	EnrollmentUpstream      string         `json:"enrollment_upstream"`
	EnrollmentAdmin         string         `json:"enrollment_admin_origin"`
	ViewerOrigin            string         `json:"viewer_origin,omitempty"`
	WebOrigin               string         `json:"web_origin"`
	OIDCIssuer              string         `json:"oidc_issuer"`
	OIDCClientID            string         `json:"oidc_client_id"`
	OIDCSecretEnv           string         `json:"oidc_client_secret_env"`
	Admins                  []struct {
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

// Run loads the Center configuration and serves until ctx is canceled.
func Run(ctx context.Context, path, webDir string) error {
	cfg, err := readConfig(path)
	if err != nil {
		return err
	}
	return run(ctx, cfg, nil, webDir)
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
		if err != nil || endpoint.Port() == 0 || (listener.Address != c.Enrollment.Address && (listener.Certificate == "" || listener.Key == "")) {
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
	if err != nil || u.Host != c.Web.Address || (c.StoreSocket == "") == (c.StoreNetworkConfig == "") || c.CenterID == "" ||
		c.ExecutorCA == "" || (c.EnrollmentSocket == "") == (c.EnrollmentNetworkConfig == "") ||
		(c.EnrollmentSocket != "" && !filepath.IsAbs(c.EnrollmentSocket)) || c.OIDCSecretEnv == "" || c.ExecutorDomain == "" {
		return errors.New("incomplete or overlapping Center configuration")
	}
	if (c.StateDirectory != "" && !filepath.IsAbs(c.StateDirectory)) ||
		(c.StoreNetworkConfig != "" && c.StateDirectory == "") ||
		(c.NotifySocket != "" && c.NotifyNetworkConfig != "") {
		return errors.New("invalid Center state directory or Notify transport")
	}
	admin, err := url.Parse(c.EnrollmentAdmin)
	if err != nil || admin.Scheme != "https" || admin.Hostname() == "" || admin.User != nil || admin.Path != "" ||
		admin.RawQuery != "" || admin.Fragment != "" ||
		strings.EqualFold(strings.TrimSuffix(admin.Hostname(), "."), strings.TrimSuffix(u.Hostname(), ".")) {
		return errors.New("independent HTTPS enrollment admin hostname required")
	}
	if c.ViewerOrigin != "" {
		viewer, _ := url.Parse(c.ViewerOrigin)
		if strings.EqualFold(strings.TrimSuffix(admin.Hostname(), "."), strings.TrimSuffix(viewer.Hostname(), ".")) {
			return errors.New("enrollment admin and Viewer require separate hostnames")
		}
	}
	if host, port, err := net.SplitHostPort(c.EnrollmentUpstream); err != nil || host == "" || port == "" || c.EnrollmentUpstream == c.Enrollment.Address {
		return errors.New("invalid enrollment TCP upstream")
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
	issuer, err := edgeauth.Connect(c.EnrollmentSocket, c.EnrollmentNetworkConfig)
	if err != nil {
		return err
	}
	defer issuer.HTTP.CloseIdleConnections()
	st, err := storeclient.Connect(c.StoreSocket, c.StoreNetworkConfig)
	if err != nil {
		return err
	}
	defer st.CloseIdleConnections()
	if _, err := st.Expire(ctx); err != nil {
		return err
	}
	var states *statewire.Client
	if c.StoreNetworkConfig != "" {
		origin, transport, err := centerservicetls.Dial(c.StoreNetworkConfig, 3*time.Second)
		if err != nil {
			return err
		}
		states, err = statewire.NetworkClient(origin, transport)
		if err != nil {
			return err
		}
	} else {
		states = statewire.NewClient(c.StoreSocket)
	}
	defer states.CloseIdleConnections()
	login, err := centeroidc.New(ctx, centeroidc.Config{Issuer: c.OIDCIssuer, ClientID: c.OIDCClientID, ClientSecret: secret, RedirectURL: c.WebOrigin + "/auth/callback"}, states, idpClient)
	if err != nil {
		return err
	}
	web, err := centeroidc.NewWeb(login, states, c.WebOrigin, http.SameSiteLaxMode)
	if err != nil {
		return err
	}
	identity, err := centeridentity.New(issuer, centeridentity.Executor, c.ExecutorDomain)
	if err != nil {
		return err
	}
	workerIdentity, err := centeridentity.New(issuer, centeridentity.Worker, c.ExecutorDomain)
	if err != nil {
		return err
	}
	var notifications *centernotifyunix.Client
	if c.NotifyNetworkConfig != "" {
		origin, transport, err := centerservicetls.Dial(c.NotifyNetworkConfig, 3*time.Second)
		if err != nil {
			return err
		}
		notifications, err = centernotifyunix.NetworkClient(origin, transport)
		if err != nil {
			return err
		}
	} else if c.NotifySocket != "" {
		notifications = centernotifyunix.NewClient(c.NotifySocket)
	}
	scheduler := centerschedule.Scheduler{CenterID: c.CenterID, Store: st, Authority: st}
	executor := centerexecutor.Handler{Identity: identity, ReconcileInterval: time.Second}
	if notifications != nil {
		defer notifications.CloseIdleConnections()
		executor.WatchHints = notifications.Watch
		scheduler.Notify = notifications
	}
	executor.Scheduler = scheduler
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
	mountEdge(workerRoutes, workerIdentity, issuer, false)
	mountEdge(executorRoutes, identity, issuer, true)
	stateDir := c.StateDirectory
	if stateDir == "" {
		stateDir = filepath.Dir(c.StoreSocket)
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return err
	}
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
	webRoutes.Handle("GET /v1/admin/enrollment", admin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, c.EnrollmentAdmin, http.StatusSeeOther)
	})))
	webRoutes.Handle("GET /v1/admin/policy", admin(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if _, ok := chatSessionUser(web, out, r); !ok {
			return
		}
		values := r.URL.Query()
		q := storeprotocol.ExecutionPolicyRequest{WorkspaceID: values.Get("workspace_id"), AgentID: values.Get("agent_id"), ExecutorID: values.Get("executor_id")}
		if issuer, id := values.Get("issuer"), values.Get("subject"); issuer != "" || id != "" {
			q.User = &centerpolicy.Subject{Issuer: issuer, ID: id}
		}
		if after := values.Get("after"); after != "" {
			var err error
			q.After, err = strconv.ParseUint(after, 10, 64)
			if err != nil {
				http.Error(out, "invalid policy cursor", http.StatusBadRequest)
				return
			}
		}
		p, err := st.ExecutionPolicy(r.Context(), q)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, p)
	})))
	webRoutes.Handle("POST /v1/admin/policy/grant", admin(adminPolicyChange(web, c.WebOrigin, st.ChangePolicyGrant)))
	webRoutes.Handle("POST /v1/admin/policy/delegation", admin(adminPolicyChange(web, c.WebOrigin, st.ChangePolicyDelegation)))
	webRoutes.Handle("POST /v1/admin/workspace-handoff", admin(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != c.WebOrigin {
			http.Error(out, "invalid origin", http.StatusForbidden)
			return
		}
		var q centerprotocol.WorkspaceHandoff
		if err := servicehttp.Decode(r.Body, 4096, &q); err != nil {
			http.Error(out, "invalid workspace handoff", http.StatusBadRequest)
			return
		}
		if err := st.HandoffWorkspace(r.Context(), q); err != nil {
			if errors.Is(err, storeprotocol.ErrFenced) {
				http.Error(out, "workspace handoff denied", http.StatusConflict)
				return
			}
			chatWriteStoreErr(out, err)
			return
		}
		out.WriteHeader(http.StatusNoContent)
	})))
	webRoutes.Handle("GET /v1/admin/alerts", admin(adminAlertsHandler(web, alerts)))
	mountJobsWebAPI(webRoutes, web, st, c.ViewerOrigin)
	mountChatAPI(webRoutes, web, st)
	mountAgentExecutorAccess(webRoutes, web, st, c.WebOrigin)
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
	workerTLS := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{workerCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, SessionTicketsDisabled: true}
	ipGate := ipPolicyMiddleware(centerpolicy.IPPolicy{Rules: c.IPRules}, alerts)
	syncCtx, cancelSync := context.WithCancel(ctx)
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		reconcileNodeRoutes(syncCtx, issuer, st)
	}()
	defer func() {
		cancelSync()
		<-syncDone
	}()
	return serve(ctx, []endpoint{
		{c.Web.Address, webTLS, webRoutes},
		{c.Executor.Address, nodeTLS, ipGate(executorRoutes)},
		{c.Worker.Address, workerTLS, ipGate(workerRoutes)},
	}, scheduler, c.Enrollment.Address, c.EnrollmentUpstream)
}

type endpoint struct {
	addr string
	tls  *tls.Config
	h    http.Handler
}

func serve(parent context.Context, ends []endpoint, s centerschedule.Scheduler, enrollAddress, enrollUpstream string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	netCfg := net.ListenConfig{}
	servers := make([]*http.Server, 0, len(ends))
	done := make(chan error, len(ends)+2)
	relay, err := netCfg.Listen(ctx, "tcp", enrollAddress)
	if err != nil {
		return err
	}
	defer relay.Close()
	go func() { done <- relayEnrollment(ctx, relay, enrollUpstream) }()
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

func adminPolicyChange[Q any](web *centeroidc.Web, webOrigin string, change func(context.Context, Q) (uint64, error)) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if _, ok := chatRequireUser(web, out, r); !ok {
			return
		}
		if origin := r.Header.Get("Origin"); origin != webOrigin {
			http.Error(out, "invalid origin", http.StatusForbidden)
			return
		}
		var body Q
		if servicehttp.Decode(r.Body, 8192, &body) != nil {
			http.Error(out, "invalid policy change", http.StatusBadRequest)
			return
		}
		rev, err := change(r.Context(), body)
		if errors.Is(err, storeprotocol.ErrFenced) {
			http.Error(out, "policy denied", http.StatusForbidden)
			return
		}
		if errors.Is(err, storeprotocol.ErrConflict) {
			http.Error(out, "rule already exists or has changed; refresh rules", http.StatusConflict)
			return
		}

		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, map[string]uint64{"revision": rev})
	})
}
