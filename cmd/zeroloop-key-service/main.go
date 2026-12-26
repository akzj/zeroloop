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
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/serviceunix"
	"github.com/akzj/zeroloop/internal/storeclient"
)

type config struct {
	ImageKey                                  string
	Socket, State, StoreSocket                string
	NetworkConfig, StoreNetworkConfig         string
	VaultAddress, VaultKey, WorkspaceStateKey string
	EdgeKeyDir                                string
	Callers                                   []struct {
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
		!filepath.IsAbs(c.State) || filepath.Dir(c.State) != filepath.Dir(c.Socket) || (c.StoreSocket != "" && !filepath.IsAbs(c.StoreSocket)) || c.State == c.Socket {
		return errors.New("invalid Key Service configuration")
	}
	if c.WorkspaceStateKey != "" && !keyservice.ValidWorkspaceStateKey(c.WorkspaceStateKey, c.VaultKey) {
		return errors.New("WorkspaceStateKey must identify a separate Vault Transit key")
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
	store, err := storeclient.Connect(c.StoreSocket, c.StoreNetworkConfig)
	if err != nil {
		return err
	}
	defer store.CloseIdleConnections()
	service, err := keyservice.Open(c.State, c.VaultKey, store, executors, vault, store)
	if err != nil {
		return err
	}
	if c.ImageKey != "" {
		if !keyservice.ValidImageKey(c.ImageKey, c.VaultKey, c.WorkspaceStateKey) {
			return errors.New("ImageKey must be a dedicated Transit key")
		}
		service.ImageKey = c.ImageKey
		service.ImageAuthority = store
		service.WorkspaceRegistry = store
	}
	service.WorkspaceStateKey = c.WorkspaceStateKey
	if c.WorkspaceStateKey != "" {
		service.WorkspaceRegistry = store
	}
	if c.EdgeKeyDir != "" {
		if !filepath.IsAbs(c.EdgeKeyDir) {
			return errors.New("absolute edge key directory required")
		}
		service.EdgeKeys, err = centersecret.LoadKeyRing(c.EdgeKeyDir)
		if err != nil {
			return err
		}
		if len(service.EdgeKeys) == 0 {
			return errors.New("no Key Service HPKE private keys")
		}
		service.Registry = store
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
	local := httpServer(handler)
	if c.NetworkConfig == "" {
		return centerservicetls.ServeServers(ctx, l, local, "", nil)
	}
	network, tlsConfig, err := centerservicetls.Load(c.NetworkConfig)
	if err != nil {
		return err
	}
	remote, err := service.NetworkRoutes(network.Roles)
	if err != nil {
		return err
	}
	networkServer := httpServer(remote)
	networkServer.TLSConfig = tlsConfig
	return centerservicetls.ServeServers(ctx, l, local, network.Address, networkServer)
}

func httpServer(handler http.Handler) *http.Server {
	return &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second}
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
