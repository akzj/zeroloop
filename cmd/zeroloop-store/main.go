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

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centeroidc/statewire"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/event"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/rpc"
	"github.com/akzj/zeroloop/internal/telemetry"
)

func main() {
	telemetry.Configure("store")
	dir := flag.String("dir", "", "required private Store directory (0700)")
	enrollmentSocket := flag.String("enrollment-socket", "", "optional Enrollment-only Unix socket in a dedicated private directory")
	remote := flag.String("network-config", "", "optional private mTLS dispatch configuration file")
	flag.Parse()
	if *dir == "" || flag.NArg() != 0 {
		log.Fatal("-dir is required; no positional arguments")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *dir, *remote, *enrollmentSocket); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, dir, remote, enrollmentSocket string) error {
	l, err := rpc.Listen(filepath.Join(dir, "store.sock"))
	if err != nil {
		return err
	}
	defer l.Close()
	bus := event.NewBus()
	store, err := storeimpl.OpenJSONWithEvents(filepath.Join(dir, "store.json"), bus)
	if err != nil {
		return err
	}
	local := http.NewServeMux()
	rpc.RegisterEvents(local, bus)
	local.Handle(statewire.Prefix, statewire.Routes(new(centeroidc.MemoryFlows), &centeroidc.MemorySessions{RecordEmail: store.RecordEmail}))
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

func serveStore(ctx context.Context, l net.Listener, local http.Handler, store rpc.Backend, remote string) error {
	if remote == "" {
		return centerservicetls.Serve(ctx, l, rpc.RuntimeHandler(local), "", nil, nil)
	}
	cfg, tlsConfig, err := centerservicetls.Load(remote)
	if err != nil {
		return err
	}
	return centerservicetls.Serve(ctx, l, rpc.RuntimeHandler(local), cfg.Address, tlsConfig, rpc.ServiceHandler(local, store, cfg))
}
