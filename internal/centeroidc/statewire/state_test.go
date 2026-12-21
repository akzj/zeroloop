package statewire

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/serviceunix"
)

func TestTwoCenterClientsShareOneShotFlowAndSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("private Unix sockets")
	}
	dir, err := os.MkdirTemp("/tmp", "zl-auth-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "store.sock")
	l, err := serviceunix.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: Routes(new(centeroidc.MemoryFlows), new(centeroidc.MemorySessions)), ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	defer func() {
		_ = srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	a, b := NewClient(path), NewClient(path)
	defer a.CloseIdleConnections()
	defer b.CloseIdleConnections()
	ctx := t.Context()
	state := strings.Repeat("s", 43)
	browser := sha256.Sum256([]byte("fixture browser"))
	flow := centeroidc.Flow{Nonce: strings.Repeat("n", 43), Verifier: strings.Repeat("v", 43), BrowserHash: browser, ExpiresAt: time.Now().Add(time.Minute)}
	if err := a.Save(ctx, state, flow); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Consume(ctx, state, [32]byte{3}, time.Now()); !errors.Is(err, centeroidc.ErrDenied) {
		t.Fatalf("wrong browser: %v", err)
	}
	results := make(chan error, 2)
	for _, c := range []*Client{a, b} {
		go func() {
			f, err := c.Consume(ctx, state, browser, time.Time{})
			if err == nil && f.Nonce != flow.Nonce {
				err = errors.New("wrong flow")
			}
			results <- err
		}()
	}
	var count int
	for range 2 {
		if err := <-results; err == nil {
			count++
		} else if !errors.Is(err, centeroidc.ErrDenied) {
			t.Fatal(err)
		}
	}
	if count != 1 {
		t.Fatalf("successful consumes = %d", count)
	}
	key := sha256.Sum256([]byte("fixture cookie"))
	want := centeroidc.Session{Subject: centerpolicy.Subject{Issuer: "https://issuer.fixture", ID: "user-a"}, ExpiresAt: time.Now().Add(time.Minute)}
	if err := a.Replace(ctx, [32]byte{}, key, want); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Current(ctx, key); err != nil || got.Subject != want.Subject {
		t.Fatalf("cross-replica session = %+v %v", got, err)
	}
	if err := b.Revoke(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Current(ctx, key); !errors.Is(err, centeroidc.ErrDenied) {
		t.Fatalf("cross-replica logout = %v", err)
	}
}
