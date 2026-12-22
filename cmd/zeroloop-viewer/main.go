package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centerkeysvc"
	"github.com/akzj/zeroloop/internal/centeroidc"
)

func main() {
	addr := flag.String("listen", "", "HTTPS listen address")
	origin := flag.String("origin", "", "Viewer HTTPS origin")
	cert := flag.String("tls-cert", "", "TLS certificate")
	key := flag.String("tls-key", "", "TLS private key")
	issuer := flag.String("oidc-issuer", "", "OIDC issuer URL")
	clientID := flag.String("oidc-client-id", "", "Viewer OIDC client ID")
	keySocket := flag.String("key-service-socket", "", "Key Service Unix socket")
	flag.Parse()
	secret := os.Getenv("ZEROLOOP_VIEWER_OIDC_SECRET")
	if *addr == "" || *origin == "" || *cert == "" || *key == "" || *issuer == "" || *clientID == "" || secret == "" || flag.NArg() != 0 {
		log.Fatal("Viewer requires HTTPS settings, OIDC settings and ZEROLOOP_VIEWER_OIDC_SECRET")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	login, err := centeroidc.New(ctx, centeroidc.Config{
		Issuer: *issuer, ClientID: *clientID, ClientSecret: secret, RedirectURL: *origin + "/auth/callback",
	}, new(centeroidc.MemoryFlows), nil)
	if err != nil {
		log.Fatal(err)
	}
	web, err := centeroidc.NewWeb(login, new(centeroidc.MemorySessions), *origin)
	if err != nil {
		log.Fatal(err)
	}
	var keyClient *centerkeysvc.Client
	if *keySocket != "" {
		keyClient, err = centerkeysvc.NewClient(*keySocket, os.Getenv("ZEROLOOP_KEY_SERVICE_TOKEN"))
		if err != nil {
			log.Fatal(err)
		}
		defer keyClient.Close()
	}
	mux := http.NewServeMux()
	mux.Handle("/auth/", web.Routes())
	mountViewer(mux, web, keyClient, *origin)
	mux.HandleFunc("GET /v1/session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, err := web.User(r)
		if err != nil {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(user)
	})
	server := &http.Server{Addr: *addr, Handler: viewerHeaders(mux), ReadHeaderTimeout: 5 * time.Second}
	stopServer := context.AfterFunc(ctx, func() {
		_ = server.Close()
	})
	defer stopServer()
	if err := server.ListenAndServeTLS(*cert, *key); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
