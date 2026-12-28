// zeroloop-enrollment issues node certificates and HPKE bindings.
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
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/serviceunix"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/gin-gonic/gin"
)

type listener struct {
	Address, Certificate, Key string
}

type config struct {
	Join                                                                    *joinConfig
	CenterAdminSocket                                                       string
	Directory, Socket, KeyServiceSocket                                     string
	NetworkConfig, KeyServiceNetworkConfig, StoreSocket, StoreNetworkConfig string
	CA, CAKey, TrustDomain, BindingKey                                      string
	AdminOrigin, OIDCIssuer, OIDCClientID, OIDCSecretEnv, ApprovalTokenEnv  string
	Admin, Redemption                                                       listener
	Admins                                                                  []centerpolicy.Subject
}

func main() {
	path := flag.String("config", "", "required configuration file")
	csrPath := flag.String("issue-csr", "", "reissue for a registered node with the same TLS key")
	node := flag.String("node", "", "reissue node ID")
	role := flag.String("role", "", "reissue node role")
	flag.Parse()
	if *path == "" || flag.NArg() != 0 || (*csrPath == "" && (*node != "" || *role != "")) {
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
	if os.Getenv("GIN_MODE") == "" {
		gin.SetMode(gin.ReleaseMode)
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
	local, err := centerenroll.OpenRegistry(filepath.Join(c.Directory, "registry.json"))
	if err != nil {
		return err
	}
	nodeStore, err := storeclient.Connect(c.StoreSocket, c.StoreNetworkConfig)
	if err != nil {
		return err
	}
	defer nodeStore.CloseIdleConnections()
	ca, roots, err := centerenroll.LoadLocalCA(c.CA, c.CAKey, c.TrustDomain)
	if err != nil {
		return err
	}
	bindingKey, err := readKey(c.BindingKey)
	if err != nil {
		return err
	}
	approval, err := keyservice.Connect(c.KeyServiceSocket, c.KeyServiceNetworkConfig, os.Getenv(c.ApprovalTokenEnv))
	if err != nil {
		return err
	}
	defer approval.Close()
	authority, err := edgeauth.OpenAuthority(filepath.Join(c.Directory, "hpke.json"), nodeStore, roots, c.TrustDomain, bindingKey,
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
	enrollment := centerenroll.Service{Store: local}
	issuer := centerenroll.Issuer{Enrollment: enrollment, Signer: ca, Roots: roots, TrustDomain: c.TrustDomain,
		Admit: func(ctx context.Context, invitationID string) error {
			binding, actor, err := local.CertificateBinding(ctx, invitationID)
			if err != nil {
				return err
			}
			route := binding.Route
			return nodeStore.EnrollNode(ctx, storeprotocol.EnrollNodeRequest{
				Node: centeridentity.Node{Role: route.Role, ID: route.ID}, Name: route.ExecutorName,
				TLSHash: binding.TLSHash, WorkerSignKey: route.WorkerSignKey, Actor: actor,
			})
		},
	}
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
	joins, err := newJoin(c, issuer, bindingKey.Public().(ed25519.PublicKey))
	if err != nil {
		return err
	}
	admin := adminRoutes(c, web, enrollment, nodeStore.RevokeNode, authority, joins)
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

	renewal, err := centerenroll.NewRenewal(filepath.Join(c.Directory, "renewals.json"), nodeStore, ca, roots, c.TrustDomain)
	if err != nil {
		return err
	}
	adminServer := httpServer(admin)
	issuer.Renewal = renewal
	redemptionServer := httpServer(joins.routes(issuer.RedemptionHandler()))
	redemptionServer.TLSConfig.ClientAuth = tls.VerifyClientCertIfGiven
	redemptionServer.TLSConfig.ClientCAs = roots
	redemptionServer.TLSConfig.SessionTicketsDisabled = true
	internalRoutes := authority.Routes()
	var networkAddress string
	var networkServer *http.Server
	if c.NetworkConfig != "" {
		network, config, err := centerservicetls.Load(c.NetworkConfig)
		if err != nil {
			return err
		}
		networkAddress = network.Address
		networkServer = httpServer(edgeauth.ServiceHandler(internalRoutes, network.Roles))
		networkServer.TLSConfig = config
	}
	internalCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer adminServer.Close()
	defer redemptionServer.Close()
	done := make(chan error, 4)
	if c.CenterAdminSocket != "" {
		if !filepath.IsAbs(c.CenterAdminSocket) || filepath.Dir(c.CenterAdminSocket) == filepath.Dir(c.Socket) {
			return errors.New("CenterAdminSocket needs its own private directory")
		}
		l, err := serviceunix.Listen(c.CenterAdminSocket)
		if err != nil {
			return err
		}
		defer l.Close()
		server := httpServer(adminRoutes(c, nil, enrollment, nodeStore.RevokeNode, authority, joins))
		defer server.Close()
		go func() { done <- server.Serve(l) }()
	}
	go func() { done <- adminServer.ServeTLS(adminListener, c.Admin.Certificate, c.Admin.Key) }()
	go func() {
		done <- redemptionServer.ServeTLS(redemptionListener, c.Redemption.Certificate, c.Redemption.Key)
	}()
	go func() {
		done <- centerservicetls.ServeServers(internalCtx, socket, httpServer(internalRoutes), networkAddress, networkServer)
	}()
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
