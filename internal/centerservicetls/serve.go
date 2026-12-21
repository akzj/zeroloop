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
	localServer := server(localHandler)
	defer localServer.Close()
	if (config == nil) != (address == "") || (config == nil) != (remoteHandler == nil) {
		return errors.New("incomplete separate TLS listener configuration")
	}
	var network net.Listener
	var networkServer *http.Server
	if config != nil {
		var err error
		network, err = (&net.ListenConfig{}).Listen(ctx, "tcp", address)
		if err != nil {
			return err
		}
		defer network.Close()
		networkServer = server(remoteHandler)
		networkServer.TLSConfig = config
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
