// zeroloop-store runs the JSON Store with local management and optional mTLS dispatch.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centeroidc/statewire"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
)

func main() {
	dir := flag.String("dir", "", "required private Store directory (0700)")
	remote := flag.String("network-config", "", "optional private mTLS dispatch configuration file")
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
	l, err := centerstoreunix.Listen(filepath.Join(dir, "store.sock"))
	if err != nil {
		return err
	}
	defer l.Close()
	store, err := centerstore.OpenJSON(filepath.Join(dir, "store.json"))
	if err != nil {
		return err
	}
	local := http.NewServeMux()
	local.Handle(statewire.Prefix, statewire.Routes(new(centeroidc.MemoryFlows), new(centeroidc.MemorySessions)))
	local.Handle("/", centerstoreunix.Handler(store))
	if remote == "" {
		return centerservicetls.Serve(ctx, l, local, "", nil, nil)
	}
	cfg, tlsConfig, err := centerservicetls.Load(remote)
	if err != nil {
		return err
	}
	return centerservicetls.Serve(ctx, l, local, cfg.Address, tlsConfig, centerstoreunix.ServiceHandler(local, store, cfg))
}
