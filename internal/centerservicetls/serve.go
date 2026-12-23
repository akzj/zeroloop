package centerservicetls

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"time"
)

// Serve runs the local administrator listener and optionally a distinct TLS
// listener with a different handler. An error on either closes both listeners.
func Serve(ctx context.Context, local net.Listener, localHandler http.Handler, address string, config *tls.Config, remoteHandler http.Handler) error {
	server := func(handler http.Handler) *http.Server {
		return &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second,
			WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 4096}
	}
	if (config == nil) != (remoteHandler == nil) {
		return errors.New("incomplete separate TLS listener configuration")
	}
	var networkServer *http.Server
	if config != nil {
		networkServer = server(remoteHandler)
		networkServer.TLSConfig = config
	}
	return ServeServers(ctx, local, server(localHandler), address, networkServer)
}

// ServeServers lets each service keep its own request deadlines and handlers.
func ServeServers(ctx context.Context, local net.Listener, localServer *http.Server, address string, networkServer *http.Server) error {
	defer localServer.Close()
	if (networkServer == nil) != (address == "") || (networkServer != nil && networkServer.TLSConfig == nil) {
		return errors.New("incomplete separate TLS listener configuration")
	}
	var network net.Listener
	if networkServer != nil {
		var err error
		network, err = (&net.ListenConfig{}).Listen(ctx, "tcp", address)
		if err != nil {
			return err
		}
		defer network.Close()
		defer networkServer.Close()
	}
	done := make(chan error, 2)
	go func() { done <- localServer.Serve(local) }()
	if networkServer != nil {
		go func() { done <- networkServer.ServeTLS(network, "", "") }()
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
