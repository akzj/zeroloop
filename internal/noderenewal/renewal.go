// Package noderenewal rotates node TLS certificates without replacing their keys.
package noderenewal

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"log/slog"
	randv2 "math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/jsonfile"
)

type Options struct {
	origin, serverCA, nodeCA string
}

func (o *Options) Flags(flags *flag.FlagSet) {
	flags.StringVar(&o.origin, "renew-url", "", "Center enrollment HTTPS origin for certificate renewal")
	flags.StringVar(&o.serverCA, "renew-ca", "", "trusted enrollment server CA PEM")
	flags.StringVar(&o.nodeCA, "node-ca", "", "trusted node signing CA PEM")
}

func (o Options) Valid() bool {
	return (o.origin == "") == (o.serverCA == "") && (o.origin == "") == (o.nodeCA == "")
}

func (o Options) Enabled() bool { return o.origin != "" }

type activeCertificate struct {
	cert    tls.Certificate
	changed chan struct{}
}

type Manager struct {
	role           centeridentity.Role
	endpoint, path string
	roots          *x509.CertPool
	http           *http.Client
	current        atomic.Pointer[activeCertificate]
}

func New(opts Options, role centeridentity.Role, path string, initial tls.Certificate) (*Manager, error) {
	var route string
	switch role {
	case centeridentity.Executor:
		route = enrollmentprotocol.ExecutorRenewalPath
	case centeridentity.Worker:
		route = enrollmentprotocol.WorkerRenewalPath
	default:
		return nil, errors.New("invalid renewal role")
	}
	leaf := initial.Leaf
	if leaf == nil || len(leaf.URIs) != 1 || leaf.URIs[0].Scheme != "spiffe" ||
		!strings.HasPrefix(leaf.URIs[0].Path, "/"+string(role)+"/") {
		return nil, errors.New("renewal requires a matching node certificate")
	}
	u, err := url.Parse(opts.origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("renewal requires an HTTPS enrollment origin")
	}
	parseRoots := func(path string) (*x509.CertPool, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(raw) {
			return nil, errors.New("invalid renewal CA bundle")
		}
		return roots, nil
	}
	serverRoots, err := parseRoots(opts.serverCA)
	if err != nil {
		return nil, err
	}
	nodeRoots, err := parseRoots(opts.nodeCA)
	if err != nil {
		return nil, err
	}
	if _, ok := initial.PrivateKey.(ed25519.PrivateKey); !ok {
		return nil, errors.New("renewal requires an Ed25519 TLS key")
	}
	r := &Manager{
		role: role, endpoint: strings.TrimRight(opts.origin, "/") + route, path: path, roots: nodeRoots,
	}
	r.current.Store(&activeCertificate{cert: initial, changed: make(chan struct{})})
	r.http = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: serverRoots, GetClientCertificate: r.ClientCertificate,
	}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return r, nil
}

func (r *Manager) ClientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return &r.current.Load().cert, nil
}

// Changed closes when the current certificate has been replaced on disk and in memory.
func (r *Manager) Changed() <-chan struct{} { return r.current.Load().changed }

func (r *Manager) renew(ctx context.Context) error {
	old := r.current.Load()
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, old.cert.PrivateKey)
	if err != nil {
		return err
	}
	var response enrollmentprotocol.RedemptionResponse
	if err := edgeauth.Call(ctx, r.http, r.endpoint, enrollmentprotocol.RenewalRequest{CSR: csr}, &response); err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(response.Certificate)
	if err != nil || leaf.IsCA || len(leaf.URIs) != 1 || leaf.URIs[0].String() != old.cert.Leaf.URIs[0].String() ||
		!bytes.Equal(leaf.RawSubjectPublicKeyInfo, old.cert.Leaf.RawSubjectPublicKeyInfo) || !leaf.NotAfter.After(old.cert.Leaf.NotAfter) {
		return errors.New("invalid renewed node certificate")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: r.roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return err
	}
	if err := replaceCertificate(r.path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: response.Certificate})); err != nil {
		return err
	}
	r.current.Store(&activeCertificate{cert: tls.Certificate{
		Certificate: [][]byte{response.Certificate}, Leaf: leaf, PrivateKey: old.cert.PrivateKey,
	}, changed: make(chan struct{})})
	r.http.CloseIdleConnections()
	close(old.changed)
	return nil
}

func renewalTime(leaf *x509.Certificate) time.Time {
	lifetime := leaf.NotAfter.Sub(leaf.NotBefore)
	lead := min(8*time.Hour, lifetime/3)
	jitter := min(time.Hour, lead/4)
	if jitter > 0 {
		lead -= randv2.N(jitter)
	}
	return leaf.NotAfter.Add(-lead)
}

func (r *Manager) Run(ctx context.Context) {
	defer r.http.CloseIdleConnections()
	for ctx.Err() == nil {
		leaf := r.current.Load().cert.Leaf
		next := renewalTime(leaf)
		retry := time.Second
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(minTime(next, leaf.NotAfter))):
			}
			remaining := time.Until(leaf.NotAfter)
			if remaining <= 0 {
				slog.Error("node certificate expired", "role", r.role, "not_after", leaf.NotAfter)
				return
			}
			if err := r.renew(ctx); err == nil {
				slog.Info("node certificate renewed", "role", r.role, "not_after", r.current.Load().cert.Leaf.NotAfter)
				break
			} else if ctx.Err() == nil {
				slog.Warn("node certificate renewal failed", "role", r.role, "error", err, "remaining", time.Until(leaf.NotAfter))
			}
			retry = min(retry*2, 5*time.Minute)
			next = time.Now().Add(retry/2 + randv2.N(retry/2))
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func replaceCertificate(path string, encoded []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".certificate-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Write(encoded); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return jsonfile.SyncDir(dir)
}
