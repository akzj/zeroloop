package center

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/serviceunix"
)

func fixtureEnrollment(t *testing.T, ctx context.Context, dir string, cfg *config, caPath, caKeyPath string, store *centerstore.JSON) {
	t.Helper()
	ca, roots, err := centerenroll.LoadLocalCA(caPath, caKeyPath, cfg.ExecutorDomain)
	if err != nil {
		t.Fatal(err)
	}
	_, signing, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := edgeauth.OpenAuthority(filepath.Join(dir, "hpke.json"), store, roots, cfg.ExecutorDomain, signing, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.EnrollmentSocket = filepath.Join(dir, "enrollment.sock")
	cfg.EnrollmentAdmin = "https://enrollment.localhost:443"
	socket, err := serviceunix.Listen(cfg.EnrollmentSocket)
	if err != nil {
		t.Fatal(err)
	}
	routes := http.NewServeMux()
	routes.Handle("GET "+edgeauth.NodeRoutesPath, edgeauth.NodeRoutesHandler(store))
	routes.Handle("/", keys.Routes())
	internal := &http.Server{Handler: routes}
	go internal.Serve(socket)
	t.Cleanup(func() { _ = internal.Close() })
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.EnrollmentUpstream = listener.Addr().String()
	issuer := centerenroll.Issuer{Enrollment: centerenroll.Service{Store: store}, Signer: ca, Roots: roots, TrustDomain: cfg.ExecutorDomain}
	server := &http.Server{Handler: issuer.RedemptionHandler()}
	go server.ServeTLS(listener, cfg.Enrollment.Certificate, cfg.Enrollment.Key)
	t.Cleanup(func() { _ = server.Close() })
}
