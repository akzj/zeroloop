package edgeauth

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centersecret"
	jose "github.com/go-jose/go-jose/v4"
)

type fixtureRegistry struct{}

func (fixtureRegistry) Binding(_ context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	return centeridentity.Binding{Node: node, Enabled: true}, nil
}

func TestDirectoryRejectsUntrustedAndOldBindings(t *testing.T) {
	ctx := t.Context()
	root, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := OpenAuthority(filepath.Join(t.TempDir(), "keys.json"), fixtureRegistry{}, x509.NewCertPool(), "edge.fixture", private, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.Publish("node-a", ExecutorInput, first.PublicKey().Bytes()); err != nil {
		t.Fatal(err)
	}
	original, err := authority.status(ctx, "node-a", ExecutorInput)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.Publish("node-a", ExecutorInput, second.PublicKey().Bytes()); err != nil {
		t.Fatal(err)
	}
	current, err := authority.status(ctx, "node-a", ExecutorInput)
	if err != nil {
		t.Fatal(err)
	}
	response := current
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	dir := &Directory{HTTP: server.Client(), Origin: server.URL, Root: root}
	key, err := dir.Key(ctx, "node-a", ExecutorInput)
	if err != nil || !key.Equal(second.PublicKey()) {
		t.Fatalf("valid key: %v", err)
	}
	expired := dir.cache["node-a/"+ExecutorInput]
	expired.statement.Expires = time.Now().Add(-time.Second)
	dir.cache["node-a/"+ExecutorInput] = expired
	response = original
	if _, err := dir.Key(ctx, "node-a", ExecutorInput); err == nil {
		t.Fatal("accepted a lower version")
	}
	_, foreign, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bad, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: foreign}, nil)
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(Statement{"node-a", ExecutorInput, centersecret.KeyID(first.PublicKey().Bytes()), first.PublicKey().Bytes(), 99, time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	invalid, err := bad.Sign(content)
	if err != nil {
		t.Fatal(err)
	}
	response, err = invalid.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Key(ctx, "node-a", ExecutorInput); err == nil {
		t.Fatal("accepted a foreign signature")
	}
}

func TestDirectoryCachesPerNodeAtFleetScale(t *testing.T) {
	root, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: private}, nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	public := key.PublicKey().Bytes()
	const nodes = 5000
	lookups := make(chan struct{}, nodes+1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+StatusPath+"{subject}/{purpose}", func(w http.ResponseWriter, r *http.Request) {
		lookups <- struct{}{}
		payload, _ := json.Marshal(Statement{r.PathValue("subject"), r.PathValue("purpose"), centersecret.KeyID(public), public, 1, time.Now().Add(Lifetime)})
		jws, _ := signer.Sign(payload)
		value, _ := jws.CompactSerialize()
		_ = json.NewEncoder(w).Encode(value)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	dir := &Directory{HTTP: server.Client(), Origin: server.URL, Root: root}
	for i := range nodes {
		node := fmt.Sprintf("node-%d", i)
		for range 2 {
			if _, err := dir.Key(t.Context(), node, ExecutorInput); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(lookups) != nodes {
		t.Fatalf("got %d requests for %d nodes", len(lookups), nodes)
	}
}
