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
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/serviceunix"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func fixtureEnrollment(t *testing.T, ctx context.Context, dir string, cfg *config, caPath, caKeyPath string, store *storeimpl.JSON) *centerenroll.JSONRegistry {
	t.Helper()
	ca, roots, err := centerenroll.LoadLocalCA(caPath, caKeyPath, cfg.ExecutorDomain)
	if err != nil {
		t.Fatal(err)
	}
	_, signing, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	local, err := centerenroll.OpenRegistry(filepath.Join(dir, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := edgeauth.OpenAuthority(filepath.Join(dir, "hpke.json"), testNodeRegistry{store}, roots, cfg.ExecutorDomain, signing, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.EnrollmentSocket = filepath.Join(dir, "enrollment.sock")
	cfg.EnrollmentAdmin = "https://enrollment.localhost:443"
	socket, err := serviceunix.Listen(cfg.EnrollmentSocket)
	if err != nil {
		t.Fatal(err)
	}
	internal := &http.Server{Handler: keys.Routes()}
	go internal.Serve(socket)
	t.Cleanup(func() { _ = internal.Close() })
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.EnrollmentUpstream = listener.Addr().String()
	issuer := centerenroll.Issuer{Enrollment: centerenroll.Service{Store: local}, Signer: ca, Roots: roots, TrustDomain: cfg.ExecutorDomain,
		Admit: func(ctx context.Context, id string) error {
			binding, actor, err := local.CertificateBinding(ctx, id)
			if err != nil {
				return err
			}
			return store.EnrollNode(ctx, storeprotocol.EnrollNodeRequest{
				Node: centeridentity.Node{Role: binding.Route.Role, ID: binding.Route.ID},
				Name: binding.Route.ExecutorName, TLSHash: binding.TLSHash, WorkerSignKey: binding.Route.WorkerSignKey, Actor: actor,
			})
		},
	}
	server := &http.Server{Handler: issuer.RedemptionHandler()}
	go server.ServeTLS(listener, cfg.Enrollment.Certificate, cfg.Enrollment.Key)
	t.Cleanup(func() { _ = server.Close() })
	return local
}

type testNodeRegistry struct{ store *storeimpl.JSON }

func (r testNodeRegistry) Binding(ctx context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	return r.store.AuthoritativeBinding(ctx, node)
}
