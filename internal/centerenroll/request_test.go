package centerenroll

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestBindRequiresValidCSRAndUsesInvitationIdentity(t *testing.T) {
	ctx := t.Context()
	store, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := Service{Store: store}
	creds, err := s.Create(ctx, "operator", storeprotocol.InvitationSpec{ExecutorID: "node-a", Name: "db-readonly", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	csr := func() []byte {
		t.Helper()
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		uri, err := url.Parse("spiffe://fixture/worker/some-other-node")
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "untrusted subject"}, URIs: []*url.URL{uri}}, key)
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}
	good := csr()
	bad := append([]byte(nil), good...)
	bad[len(bad)-1] ^= 1
	if _, _, err := s.Bind(ctx, creds, bad); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatalf("invalid proof = %v", err)
	}
	if _, err := store.LookupExecutor(ctx, "node-a"); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("invalid proof changed state: %v", err)
	}
	got, pub, err := s.Bind(ctx, creds, good)
	if err != nil || got.ID != "node-a" || got.Name != "db-readonly" || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("valid binding = %+v, %v", got, err)
	}
	if _, _, err := s.Bind(ctx, creds, csr()); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("replacement key = %v", err)
	}
	if _, _, err := s.Bind(ctx, creds, good); err != nil {
		t.Fatalf("idempotent retry = %v", err)
	}
}
