// zeroloop-store runs the JSON Store with local management and optional mTLS dispatch.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centernotifyunix"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centeroidc/statewire"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/rpc"
)

func main() {
	dir := flag.String("dir", "", "required private Store directory (0700)")
	enrollmentSocket := flag.String("enrollment-socket", "", "optional Enrollment-only Unix socket in a dedicated private directory")
	remote := flag.String("network-config", "", "optional private mTLS dispatch configuration file")
	socket := flag.String("notify-socket", "", "private Notify Unix socket")
	network := flag.String("notify-network-config", "", "private Notify mTLS client configuration")
	flag.Parse()
	if *dir == "" || flag.NArg() != 0 {
		log.Fatal("-dir is required; no positional arguments")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *dir, *remote, *enrollmentSocket, *socket, *network); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, dir, remote, enrollmentSocket, socket, network string) error {
	l, err := rpc.Listen(filepath.Join(dir, "store.sock"))
	if err != nil {
		return err
	}
	defer l.Close()
	store, err := storeimpl.OpenJSON(filepath.Join(dir, "store.json"))
	if err != nil {
		return err
	}
	var publisher *centernotifyunix.Client
	if network != "" {
		if socket != "" {
			return errors.New("choose one Notify transport")
		}
		origin, transport, err := centerservicetls.Dial(network, 3*time.Second)
		if err != nil {
			return err
		}
		publisher, err = centernotifyunix.NetworkClient(origin, transport)
		if err != nil {
			return err
		}
	} else if socket != "" {
		publisher = centernotifyunix.NewClient(socket)
	}
	if publisher != nil {
		defer publisher.CloseIdleConnections()
		pubCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		hints := make(chan centerprotocol.AgentHint, 256)
		store.SetAgentHints(hints)
		go publisher.PublishAgents(pubCtx, hints)
	}
	local := http.NewServeMux()
	local.Handle(statewire.Prefix, statewire.Routes(new(centeroidc.MemoryFlows), new(centeroidc.MemorySessions)))
	local.Handle("/", rpc.Handler(store))
	if enrollmentSocket != "" {
		if !filepath.IsAbs(enrollmentSocket) || filepath.Dir(enrollmentSocket) == filepath.Clean(dir) {
			return errors.New("Enrollment socket must use a separate private directory")
		}
		enrollment, err := rpc.Listen(enrollmentSocket)
		if err != nil {
			return err
		}
		defer enrollment.Close()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		mainDone := make(chan error, 1)
		go func() { mainDone <- serveStore(ctx, l, local, store, remote) }()
		enrollmentDone := make(chan error, 1)
		go func() {
			enrollmentDone <- centerservicetls.Serve(ctx, enrollment, rpc.EnrollmentHandler(store), "", nil, nil)
		}()
		select {
		case err := <-mainDone:
			cancel()
			<-enrollmentDone
			return err
		case err := <-enrollmentDone:
			cancel()
			<-mainDone
			return err
		}
	}
	return serveStore(ctx, l, local, store, remote)
}

func serveStore(ctx context.Context, l net.Listener, local http.Handler, store *storeimpl.JSON, remote string) error {
	if remote == "" {
		return centerservicetls.Serve(ctx, l, rpc.RuntimeHandler(local), "", nil, nil)
	}
	cfg, tlsConfig, err := centerservicetls.Load(remote)
	if err != nil {
		return err
	}
	return centerservicetls.Serve(ctx, l, rpc.RuntimeHandler(local), cfg.Address, tlsConfig, rpc.ServiceHandler(local, store, cfg))
}
