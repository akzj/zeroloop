package statewire

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
)

func TestCrossHostSessionClientsShareStateOffDispatch(t *testing.T) {
	flows := new(centeroidc.MemoryFlows)
	sessions := new(centeroidc.MemorySessions)
	srv := httptest.NewTLSServer(Routes(flows, sessions))
	defer srv.Close()
	a, err := NetworkClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	b, err := NetworkClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseIdleConnections()
	defer b.CloseIdleConnections()
	ctx := t.Context()
	key := sha256.Sum256([]byte("cross-host cookie"))
	want := centeroidc.Session{Subject: centerpolicy.Subject{Issuer: "https://issuer.fixture", ID: "user-a"}, ExpiresAt: time.Now().Add(time.Minute)}
	if err := a.Replace(ctx, [32]byte{}, key, want); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Current(ctx, key); err != nil || got.Subject != want.Subject {
		t.Fatalf("cross-host session = %+v %v", got, err)
	}
	if err := b.Revoke(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Current(ctx, key); !errors.Is(err, centeroidc.ErrDenied) {
		t.Fatalf("cross-host logout = %v", err)
	}
	// Credentials must not appear in MemorySessions disk form — MemorySessions
	// never persists; assert the HTTP surface stays under /v1/auth/.
	res, err := srv.Client().Post(srv.URL+"/v1/change-policy-grant", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("session listener leaked dispatch route: %d", res.StatusCode)
	}
}
