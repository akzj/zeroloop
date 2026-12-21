package centerservicetls

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestServiceMTLSRequiresEnrolledIdentity(t *testing.T) {
	serverCA := makeCA(t, 1)
	centers := makeCA(t, 2)
	other := makeCA(t, 3)
	const name = "store.fixture.invalid"
	const peer = "spiffe://zeroloop.fixture/center/a"
	srvCert := serverCA.cert(t, 4, x509.ExtKeyUsageServerAuth, name, "")
	config, err := ServerConfig(srvCert, centers.pool, []string{peer})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(http.StatusNoContent) }))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.TLS = config
	s.StartTLS()
	defer s.Close()
	good := centers.cert(t, 5, x509.ExtKeyUsageClientAuth, "", peer)
	for _, c := range []struct {
		label string
		cert  tls.Certificate
		root  *x509.CertPool
		host  string
		allow bool
	}{
		{"enrolled center", good, serverCA.pool, name, true},
		{"same CA unlisted role", centers.cert(t, 6, x509.ExtKeyUsageClientAuth, "", "spiffe://zeroloop.fixture/executor/a"), serverCA.pool, name, false},
		{"same identity wrong CA", other.cert(t, 7, x509.ExtKeyUsageClientAuth, "", peer), serverCA.pool, name, false},
		{"wrong server name", good, serverCA.pool, "notify.fixture.invalid", false},
		{"wrong server roots", good, other.pool, name, false},
	} {
		t.Run(c.label, func(t *testing.T) {
			h, err := Client(c.cert, c.root, c.host, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer h.CloseIdleConnections()
			res, err := h.Get(s.URL)
			if err == nil {
				res.Body.Close()
			}
			if c.allow && (err != nil || res.StatusCode != http.StatusNoContent) {
				t.Fatalf("valid client: %v %v", res, err)
			}
			if !c.allow && err == nil {
				t.Fatalf("forbidden identity reached handler: %v", res.StatusCode)
			}
		})
	}
	anon := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: serverCA.pool, ServerName: name, MinVersion: tls.VersionTLS13}}}
	defer anon.CloseIdleConnections()
	if res, err := anon.Get(s.URL); err == nil {
		res.Body.Close()
		t.Fatal("anonymous client reached handler")
	}
	secure, err := Client(good, serverCA.pool, name, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer secure.CloseIdleConnections()
	if _, err := secure.Get("http://store.fixture.invalid/"); err == nil || !strings.Contains(err.Error(), "requires HTTPS") {
		t.Fatalf("plaintext request = %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("authorized handler calls = %d", got)
	}
}

type authority struct {
	leaf *x509.Certificate
	key  ed25519.PrivateKey
	pool *x509.CertPool
}

func makeCA(t *testing.T, serial int64) authority {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "fixture CA"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, c, c, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	p := x509.NewCertPool()
	p.AddCert(leaf)
	return authority{leaf, key, p}
}

func (a authority) cert(t *testing.T, serial int64, usage x509.ExtKeyUsage, dns, uri string) tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
	if dns != "" {
		c.DNSNames = []string{dns}
	}
	if uri != "" {
		u, err := url.Parse(uri)
		if err != nil {
			t.Fatal(err)
		}
		c.URIs = []*url.URL{u}
	}
	der, err := x509.CreateCertificate(rand.Reader, c, a.leaf, pub, a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
