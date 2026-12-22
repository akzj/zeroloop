package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/serviceunix"
)

type config struct {
	Socket, State, StoreSocket   string
	VaultAddress, VaultKey       string
	EdgeKeyDir, EnrollmentSocket string
	Workspaces                   map[string]keyservice.Workspace
	Callers                      []struct {
		keyservice.Identity
		TokenEnv string
	}
}

func run(ctx context.Context, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var c config
	dec := json.NewDecoder(io.LimitReader(f, 1<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF || !filepath.IsAbs(c.Socket) ||
		!filepath.IsAbs(c.State) || filepath.Dir(c.State) != filepath.Dir(c.Socket) || !filepath.IsAbs(c.StoreSocket) || c.State == c.Socket {
		return errors.New("invalid Key Service configuration")
	}
	var callers []keyservice.Caller
	executors := map[string]bool{}
	for _, row := range c.Callers {
		callers = append(callers, keyservice.Caller{Identity: row.Identity, Token: os.Getenv(row.TokenEnv)})
		if row.Role == keyservice.Executor {
			if c.EdgeKeyDir != "" {
				return errors.New("Executor service credentials cannot be enabled with edge keys")
			}
			executors[row.Node] = true
		}
	}
	vault, err := keyservice.NewTransit(c.VaultAddress, c.VaultKey, os.Getenv("ZEROLOOP_VAULT_TOKEN"))
	if err != nil {
		return err
	}
	store := centerstoreunix.NewClient(c.StoreSocket)
	defer store.CloseIdleConnections()
	service, err := keyservice.Open(c.State, c.VaultKey, c.Workspaces, executors, vault, store)
	if err != nil {
		return err
	}
	if c.EdgeKeyDir != "" {
		if !filepath.IsAbs(c.EdgeKeyDir) || !filepath.IsAbs(c.EnrollmentSocket) {
			return errors.New("absolute edge key and enrollment paths required")
		}
		service.EdgeKeys, err = centersecret.LoadKeyRing(c.EdgeKeyDir)
		if err != nil {
			return err
		}
		if len(service.EdgeKeys) == 0 {
			return errors.New("no Key Service HPKE private keys")
		}
		service.Registry = edgeauth.NewInternalClient(c.EnrollmentSocket)
	}
	handler, err := service.Routes(callers)
	if err != nil {
		return err
	}
	l, err := serviceunix.Listen(c.Socket)
	if err != nil {
		return err
	}
	defer l.Close()
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func main() {
	path := flag.String("config", "", "Key Service JSON configuration")
	flag.Parse()
	if *path == "" || flag.NArg() != 0 {
		log.Fatal("-config is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *path); err != nil {
		log.Fatal(err)
	}
}
