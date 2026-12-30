package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/keyservice"
)

func main() {
	addr := flag.String("listen", "", "HTTPS listen address")
	origin := flag.String("origin", "", "Viewer HTTPS origin")
	cert := flag.String("tls-cert", "", "TLS certificate")
	key := flag.String("tls-key", "", "TLS private key")
	issuer := flag.String("oidc-issuer", "", "OIDC issuer URL")
	clientID := flag.String("oidc-client-id", "", "Viewer OIDC client ID")
	keySocket := flag.String("key-service-socket", "", "Key Service Unix socket")
	keyNetwork := flag.String("key-service-network-config", "", "Key Service mTLS client configuration")
	var ancestors, imageOrigins, messageOrigins []string
	addOrigin := func(list *[]string) func(string) error {
		return func(raw string) error {
			u, err := url.Parse(raw)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" ||
				u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "'*; \t\r\n") {
				return errors.New("allowed origin must be an explicit HTTPS origin")
			}
			*list = append(*list, raw)
			return nil
		}
	}
	flag.Func("embed-origin", "HTTPS Center origin allowed to frame read-only job previews (repeatable)", addOrigin(&ancestors))
	flag.Func("image-origin", "HTTPS Center origin allowed to request fresh image keys (repeatable)", addOrigin(&imageOrigins))
	flag.Func("message-origin", "HTTPS Web UI origin trusted to read decrypted chat JSON (repeatable)", addOrigin(&messageOrigins))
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
	sameSite := http.SameSiteLaxMode
	if len(ancestors) != 0 || len(imageOrigins) != 0 || len(messageOrigins) != 0 {
		sameSite = http.SameSiteNoneMode
	}
	web, err := centeroidc.NewWeb(login, new(centeroidc.MemorySessions), *origin, sameSite)
	if err != nil {
		log.Fatal(err)
	}
	var keyClient *keyservice.Client
	if *keySocket != "" || *keyNetwork != "" {
		keyClient, err = keyservice.Connect(*keySocket, *keyNetwork, os.Getenv("ZEROLOOP_KEY_SERVICE_TOKEN"))
		if err != nil {
			log.Fatal(err)
		}
		defer keyClient.Close()
	}
	mux := http.NewServeMux()
	mux.Handle("/auth/", web.RoutesWithSilentLogin(messageOrigins))
	mux.Handle("GET /v1/session/status", sessionStatus(web, messageOrigins))
	mountViewer(mux, web, keyClient, *origin)
	if root := os.Getenv("ZEROLOOP_IMAGE_ARCHIVE"); root != "" {
		if keyClient == nil || !filepath.IsAbs(root) {
			log.Fatal("image viewer requires Key Service, absolute archive")
		}
		create := imageCreate(web, keyClient, imageOrigins)
		mux.Handle("POST /v1/image-keys", create)
		mux.Handle("OPTIONS /v1/image-keys", create)
		mux.Handle("GET /v1/replies/{workspace}/{agent}/keys/{attempt}", previewKey(web, keyClient, messageOrigins))
		mux.Handle("GET /images/{workspace}/{agent}/{message}", imageHistory(web, keyClient, root, messageOrigins...))
	}
	if keyClient != nil && len(ancestors) != 0 {
		mux.Handle("GET /preview/jobs/{workspace}/{agent}/{job}", previewJob(web, keyClient.ReadInput, keyClient.ReadOwnerOutput, ancestors))
	}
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

// sessionStatus never exposes the Viewer identity across origins.
func sessionStatus(web imageSession, origins []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin == "" || !slices.Contains(origins, origin) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if _, err := web.User(r); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
