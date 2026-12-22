// zeroloop-enrollment owns node identity and HPKE binding issuance.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/serviceunix"
)

type listener struct {
	Address, Certificate, Key string
}

type config struct {
	Directory, Socket, StoreSocket, KeyServiceSocket                       string
	CA, CAKey, TrustDomain, BindingKey                                     string
	AdminOrigin, OIDCIssuer, OIDCClientID, OIDCSecretEnv, ApprovalTokenEnv string
	Admin, Redemption                                                      listener
	Admins                                                                 []centerpolicy.Subject
}

func main() {
	path := flag.String("config", "", "required configuration file")
	importPath := flag.String("import-registry", "", "offline import from trusted Store snapshot")
	csrPath := flag.String("issue-csr", "", "offline reissue for a registered node with the same TLS key")
	node := flag.String("node", "", "reissue node ID")
	role := flag.String("role", "", "reissue node role")
	flag.Parse()
	if *path == "" || flag.NArg() != 0 || (*importPath != "" && *csrPath != "") || (*csrPath == "" && (*node != "" || *role != "")) {
		log.Fatal("-config is required")
	}
	f, err := os.Open(*path)
	if err != nil {
		log.Fatal(err)
	}
	var c config
	if err := servicehttp.Decode(f, 1<<20, &c); err != nil {
		log.Fatal(err)
	}
	_ = f.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *importPath != "" {
		if err := importNodes(c, *importPath); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *csrPath != "" {
		certificate, err := issueExisting(ctx, c, *csrPath, *node, centeridentity.Role(*role))
		if err != nil {
			log.Fatal(err)
		}
		if _, err := os.Stdout.Write(certificate); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(ctx, c); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, c config) error {
	origin, err := url.Parse(c.AdminOrigin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.Path != "" || origin.RawQuery != "" ||
		c.Admin.Address == c.Redemption.Address || len(c.Admins) == 0 ||
		!filepath.IsAbs(c.Directory) || !filepath.IsAbs(c.Socket) || c.OIDCClientID == "" || os.Getenv(c.OIDCSecretEnv) == "" {
		return errors.New("invalid enrollment configuration")
	}
	if err := os.MkdirAll(c.Directory, 0700); err != nil {
		return err
	}
	local, err := centerstore.OpenJSON(filepath.Join(c.Directory, "nodes.json"))
	if err != nil {
		return err
	}
	projection := centerstoreunix.NewClient(c.StoreSocket)
	defer projection.CloseIdleConnections()
	store := projectedStore{JSON: local, projection: projection}
	ca, roots, err := centerenroll.LoadLocalCA(c.CA, c.CAKey, c.TrustDomain)
	if err != nil {
		return err
	}
	bindingKey, err := readKey(c.BindingKey)
	if err != nil {
		return err
	}
	approval, err := keyservice.NewClient(c.KeyServiceSocket, os.Getenv(c.ApprovalTokenEnv))
	if err != nil {
		return err
	}
	defer approval.Close()
	authority, err := edgeauth.OpenAuthority(filepath.Join(c.Directory, "hpke.json"), local, roots, c.TrustDomain, bindingKey,
		func(ctx context.Context, node string, request edgeauth.Request) (any, error) {
			var result any
			var err error
			switch request.Operation {
			case edgeauth.Submit:
				var q keyservice.Request
				if json.Unmarshal(request.Payload, &q) != nil {
					return nil, edgeauth.ErrDenied
				}
				result, err = struct{}{}, approval.SubmitFor(ctx, node, q)
			case edgeauth.Collect:
				var ticket string
				if json.Unmarshal(request.Payload, &ticket) != nil {
					return nil, edgeauth.ErrDenied
				}
				result, err = approval.CollectFor(ctx, node, ticket)
			}
			if errors.Is(err, keyservice.ErrDenied) || errors.Is(err, keyservice.ErrMissing) {
				return nil, edgeauth.ErrDenied
			}
			return result, err
		})
	if err != nil {
		return err
	}
	enrollment := centerenroll.Service{Store: store}
	issuer := centerenroll.Issuer{Enrollment: enrollment, Signer: ca, Roots: roots, TrustDomain: c.TrustDomain}
	login, err := centeroidc.New(ctx, centeroidc.Config{
		Issuer: c.OIDCIssuer, ClientID: c.OIDCClientID, ClientSecret: os.Getenv(c.OIDCSecretEnv), RedirectURL: c.AdminOrigin + "/auth/callback",
	}, new(centeroidc.MemoryFlows), nil)
	if err != nil {
		return err
	}
	web, err := centeroidc.NewWeb(login, new(centeroidc.MemorySessions), c.AdminOrigin, http.SameSiteLaxMode)
	if err != nil {
		return err
	}
	admin := adminRoutes(c, web, enrollment, store, authority)
	adminListener, err := net.Listen("tcp", c.Admin.Address)
	if err != nil {
		return err
	}
	defer adminListener.Close()
	redemptionListener, err := net.Listen("tcp", c.Redemption.Address)
	if err != nil {
		return err
	}
	defer redemptionListener.Close()
	socket, err := serviceunix.Listen(c.Socket)
	if err != nil {
		return err
	}
	defer socket.Close()

	adminServer := httpServer(admin)
	redemptionServer := httpServer(issuer.RedemptionHandler())
	internalServer := httpServer(authority.Routes())
	defer adminServer.Close()
	defer redemptionServer.Close()
	defer internalServer.Close()
	done := make(chan error, 3)
	go func() { done <- adminServer.ServeTLS(adminListener, c.Admin.Certificate, c.Admin.Key) }()
	go func() {
		done <- redemptionServer.ServeTLS(redemptionListener, c.Redemption.Certificate, c.Redemption.Key)
	}()
	go func() { done <- internalServer.Serve(socket) }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		return err
	}
}

func httpServer(handler http.Handler) *http.Server {
	return &http.Server{Handler: handler, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13}, ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
}

func readKey(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("invalid binding signer PEM")
	}
	defer clear(block.Bytes)
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("binding signer must use Ed25519")
	}
	return key, nil
}

// The control plane stores the authoritative bindings. The dispatch Store
// receives public routing data only after the certificate is committed.
type projectedStore struct {
	*centerstore.JSON
	projection *centerstoreunix.Client
}

func (s projectedStore) PublishExecutorCertificate(ctx context.Context, id string, token, key [32]byte, der []byte) ([]byte, error) {
	issued, err := s.JSON.PublishExecutorCertificate(ctx, id, token, key, der)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(issued)
	if err != nil {
		return nil, err
	}
	node, err := s.LookupExecutor(ctx, filepath.Base(cert.URIs[0].Path))
	if err != nil {
		return nil, err
	}
	_, err = s.projection.RegisterExecutor(ctx, "enrollment", node.ID, node.Name)
	if errors.Is(err, centerstore.ErrConflict) {
		current, lookup := s.projection.LookupExecutor(ctx, node.ID)
		if lookup == nil && current == node {
			err = nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("publish Executor routing record: %w", err)
	}
	return issued, nil
}

func (s projectedStore) PublishWorkerCertificate(ctx context.Context, id string, token, key [32]byte, der []byte) ([]byte, error) {
	issued, err := s.JSON.PublishWorkerCertificate(ctx, id, token, key, der)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(issued)
	if err != nil {
		return nil, err
	}
	node := filepath.Base(cert.URIs[0].Path)
	pub, err := s.WorkerSignKey(ctx, node)
	if err != nil {
		return nil, err
	}
	_, err = s.projection.RegisterWorker(ctx, node, centeridentity.PublicKeyHash(cert))
	if err != nil {
		return nil, err
	}
	if err := s.projection.BindWorkerSignKey(ctx, node, pub); err != nil {
		return nil, err
	}
	return issued, nil
}
