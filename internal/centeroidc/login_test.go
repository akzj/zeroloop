package centeroidc

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOIDCOneUseBrowserBindingPKCEAndNonce(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const client = "center"
	const browser = "fixture browser secret long enough"
	var optionsMu sync.Mutex
	type expected struct{ nonce, challenge, claimAudience string }
	codes := map[string]expected{}
	var calls atomic.Int32
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := "https://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/auth", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}, "token_endpoint_auth_methods_supported": []string{"client_secret_basic"}})
		case "/jwks":
			b64 := base64.RawURLEncoding.EncodeToString
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "use": "sig", "kid": "fixture", "alg": "RS256", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
		case "/token":
			calls.Add(1)
			if r.ParseForm() != nil {
				w.WriteHeader(400)
				return
			}
			optionsMu.Lock()
			f, ok := codes[r.Form.Get("code")]
			optionsMu.Unlock()
			verifier := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(verifier[:]) != f.challenge {
				t.Error("token request had wrong PKCE verifier")
				w.WriteHeader(400)
				return
			}
			jwt, err := signFixture(key, map[string]any{"iss": issuer, "sub": "person-17", "aud": f.claimAudience, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "nonce": f.nonce, "email": "untrusted@example.invalid"})
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "opaque-fixture", "token_type": "bearer", "id_token": jwt})
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	ctx := t.Context()
	l, err := New(ctx, Config{Issuer: provider.URL, ClientID: client, ClientSecret: "fixture-only", RedirectURL: "https://center.fixture/callback"}, new(MemoryFlows), provider.Client())
	if err != nil {
		t.Fatal(err)
	}
	begin := func(code string, change func(expected) expected) string {
		t.Helper()
		raw, err := l.Begin(ctx, browser)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if q.Get("scope") != "openid email" || q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("state") == "" {
			t.Fatalf("incomplete login URL: %v", q)
		}
		f := expected{q.Get("nonce"), q.Get("code_challenge"), client}
		if change != nil {
			f = change(f)
		}
		optionsMu.Lock()
		codes[code] = f
		optionsMu.Unlock()
		return q.Get("state")
	}
	state := begin("good", nil)
	if _, err := l.Finish(ctx, strings.Repeat("x", 32), state, "good"); !errors.Is(err, ErrDenied) {
		t.Fatalf("browser mismatch = %v", err)
	}
	if subject, err := l.Finish(ctx, browser, state, "good"); err != nil || subject.ID != "person-17" || subject.Issuer != provider.URL || subject.Email != "untrusted@example.invalid" {
		t.Fatalf("subject %+v, %v", subject, err)
	}
	if _, err := l.Finish(ctx, browser, state, "good"); !errors.Is(err, ErrDenied) {
		t.Fatalf("state replay = %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected one token request, got %d", got)
	}
	state = begin("bad-nonce", func(f expected) expected { f.nonce = "another"; return f })
	if _, err := l.Finish(ctx, browser, state, "bad-nonce"); !errors.Is(err, ErrDenied) {
		t.Fatalf("nonce mismatch = %v", err)
	}
	state = begin("bad-audience", func(f expected) expected { f.claimAudience = "other-client"; return f })
	if _, err := l.Finish(ctx, browser, state, "bad-audience"); !errors.Is(err, ErrDenied) {
		t.Fatalf("audience mismatch = %v", err)
	}
}

func signFixture(key *rsa.PrivateKey, claims map[string]any) (string, error) {
	b64 := base64.RawURLEncoding.EncodeToString
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	msg := b64([]byte(`{"typ":"JWT","alg":"RS256","kid":"fixture"}`)) + "." + b64(raw)
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return msg + "." + b64(sig), nil
}
