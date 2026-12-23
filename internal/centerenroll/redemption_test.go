package centerenroll

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"

	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestRedemptionOverHTTPS(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	st, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	service := Service{Store: st}
	creds, err := service.Create(ctx, "operator", storeprotocol.InvitationSpec{ExecutorID: "node-a", Name: "fixture", ExpiresAt: now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour)}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	var calls atomic.Int64
	signer := signFunc(func(_ context.Context, n storeprotocol.Executor, pub ed25519.PublicKey) ([]byte, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("private signer detail")
		}
		u := &url.URL{Scheme: "spiffe", Host: "edge.fixture", Path: "/executor/" + n.ID}
		return x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2), URIs: []*url.URL{u}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, ca, pub, caKey)
	})
	issuer := Issuer{Enrollment: service, Signer: signer, Roots: roots, TrustDomain: "edge.fixture"}
	h := issuer.RedemptionHandler()
	s := httptest.NewTLSServer(h)
	defer s.Close()
	client := s.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	makeCSR := func() (ed25519.PublicKey, []byte) {
		t.Helper()
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		selfClaimed := &url.URL{Scheme: "spiffe", Host: "edge.fixture", Path: "/worker/not-authoritative"}
		der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{URIs: []*url.URL{selfClaimed}}, key)
		if err != nil {
			t.Fatal(err)
		}
		return pub, der
	}
	encode := func(token string, csr []byte) []byte {
		t.Helper()
		raw, err := json.Marshal(enrollmentprotocol.RedemptionRequest{InvitationID: creds.ID, Token: token, CSR: csr})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	send := func(method, path, contentType string, body io.Reader, want int) []byte {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, s.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", contentType)
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, 16<<10))
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Location") != "" {
			t.Fatalf("response: status %d, want %d, cache %q, redirects %t", res.StatusCode, want, res.Header.Get("Cache-Control"), res.Header.Get("Location") != "")
		}
		if bytes.Contains(data, []byte(creds.Token)) || bytes.Contains(data, []byte(creds.ID)) || bytes.Contains(data, []byte("private signer detail")) {
			t.Fatal("response disclosed credentials or internal details")
		}
		return data
	}
	post := func(body []byte, want int) []byte {
		t.Helper()
		return send(http.MethodPost, enrollmentprotocol.RedemptionPath, "application/json", bytes.NewReader(body), want)
	}
	pub, csr := makeCSR()
	valid := encode(creds.Token, csr)
	plainReq := httptest.NewRequest(http.MethodPost, "http://example.test"+enrollmentprotocol.RedemptionPath, bytes.NewReader(valid))
	plainReq.Header.Set("Content-Type", "application/json")
	plainReq.Header.Set("X-Forwarded-Proto", "https")
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, plainReq)
	if plain.Code != http.StatusBadRequest {
		t.Fatalf("plaintext accepted: %d", plain.Code)
	}
	send(http.MethodPost, "/v1/executor/enrollment/create", "application/json", bytes.NewReader(valid), http.StatusNotFound)
	send(http.MethodGet, enrollmentprotocol.RedemptionPath, "application/json", nil, http.StatusMethodNotAllowed)
	send(http.MethodPost, enrollmentprotocol.RedemptionPath+"?fixture=reject", "application/json", bytes.NewReader(valid), http.StatusBadRequest)
	send(http.MethodPost, enrollmentprotocol.RedemptionPath, "text/plain", bytes.NewReader(valid), http.StatusUnsupportedMediaType)
	post(append(bytes.Clone(valid), []byte(` {}`)...), http.StatusBadRequest)
	post([]byte(`{"executor_id":"self-claimed"}`), http.StatusBadRequest)
	// Reader without known length exercises the streaming body limit even when
	// the first JSON object fits and the remainder is only whitespace.
	send(http.MethodPost, enrollmentprotocol.RedemptionPath, "application/json", io.MultiReader(bytes.NewReader(valid), strings.NewReader(strings.Repeat(" ", maxRedemptionBody))), http.StatusRequestEntityTooLarge)
	badCSR := bytes.Clone(csr)
	badCSR[len(badCSR)-1] ^= 1
	denied := post(encode(creds.Token, badCSR), http.StatusForbidden)
	post(encode(strings.Repeat("A", len(creds.Token)), csr), http.StatusForbidden)
	if calls.Load() != 0 {
		t.Fatal("invalid requests reached signer")
	}
	post(valid, http.StatusServiceUnavailable)
	_, anotherCSR := makeCSR()
	if got := post(encode(creds.Token, anotherCSR), http.StatusForbidden); !bytes.Equal(got, denied) {
		t.Fatal("responses disclosed why enrollment was denied")
	}
	issued := post(valid, http.StatusOK)
	var resp enrollmentprotocol.RedemptionResponse
	if err := json.Unmarshal(issued, &resp); err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(resp.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	if !pub.Equal(leaf.PublicKey) || len(leaf.URIs) != 1 || leaf.URIs[0].String() != "spiffe://edge.fixture/executor/node-a" {
		t.Fatal("certificate did not bind invitation identity and proven key")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatal(err)
	}
	if again := post(valid, http.StatusOK); !bytes.Equal(again, issued) || calls.Load() != 2 {
		t.Fatal("successful retry did not recover the persisted certificate")
	}
	if _, err := st.RevokeExecutor(ctx, "operator", "node-a"); err != nil {
		t.Fatal(err)
	}
	if got := post(valid, http.StatusForbidden); !bytes.Equal(got, denied) || calls.Load() != 2 {
		t.Fatal("revoked invitation was retried or response disclosed why it was denied")
	}
}
