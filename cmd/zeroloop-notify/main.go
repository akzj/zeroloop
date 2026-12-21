// zeroloop-notify runs a non-durable hint service on local Unix or optional mTLS.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/akzj/zeroloop/internal/centernotifyunix"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/serviceunix"
)

func main() {
	dir := flag.String("dir", "", "required private Notify directory (0700)")
	remote := flag.String("network-config", "", "optional private mTLS hint configuration file")
	flag.Parse()
	if *dir == "" || flag.NArg() != 0 {
		log.Fatal("-dir is required; no positional arguments")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *dir, *remote); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, dir, remote string) error {
	l, err := serviceunix.Listen(filepath.Join(dir, "notify.sock"))
	if err != nil {
		return err
	}
	defer l.Close()
	local := centernotifyunix.Handler()
	if remote == "" {
		return centerservicetls.Serve(ctx, l, local, "", nil, nil)
	}
	cfg, tlsConfig, err := centerservicetls.Load(remote)
	if err != nil {
		return err
	}
	return centerservicetls.Serve(ctx, l, local, cfg.Address, tlsConfig, centernotifyunix.Protect(local, cfg.PeerURIs()))
}
