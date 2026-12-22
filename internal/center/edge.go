package center

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/edgeauth"
)

func mountEdge(mux *http.ServeMux, identity *centeridentity.Authenticator, issuer *edgeauth.InternalClient, executor bool) {
	proxy := &httputil.ReverseProxy{
		Transport: issuer.HTTP.Transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host, p.Out.Host = "http", "enrollment", "enrollment"
			p.Out.Header.Del("Authorization")
			p.Out.Header.Del("Cookie")
		},
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(w, "node TLS is required", http.StatusBadRequest)
			return
		}
		if _, err := identity.Verify(r.Context(), *r.TLS); err != nil {
			http.Error(w, "node not admitted", http.StatusForbidden)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		proxy.ServeHTTP(w, r.WithContext(ctx))
	}
	mux.HandleFunc("GET "+edgeauth.StatusPath+"{subject}/{purpose}", handler)
	if executor {
		for _, path := range []string{edgeauth.ChallengePath, edgeauth.BindPath, edgeauth.SubmitPath, edgeauth.CollectPath} {
			mux.HandleFunc("POST "+path, handler)
		}
	}
}

// relayEnrollment preserves the TLS session and all application bytes between
// the node and the independent enrollment service.
func relayEnrollment(ctx context.Context, listener net.Listener, upstream string) error {
	limit := make(chan struct{}, 256)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		select {
		case limit <- struct{}{}:
			go func() {
				defer func() { <-limit }()
				relayEnrollmentConn(ctx, conn, upstream)
			}()
		default:
			_ = conn.Close()
		}
	}
}

func relayEnrollmentConn(ctx context.Context, conn net.Conn, upstream string) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	target, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", upstream)
	if err != nil {
		return
	}
	defer target.Close()
	deadline := time.Now().Add(45 * time.Second)
	_ = conn.SetDeadline(deadline)
	_ = target.SetDeadline(deadline)
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(target, conn)
		_ = target.(*net.TCPConn).CloseWrite()
		close(done)
	}()
	_, _ = io.Copy(conn, target)
	_ = conn.Close()
	<-done
}
