// Package edgeauth authenticates edge key bindings independently of Center.
package edgeauth

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centersecret"
	jose "github.com/go-jose/go-jose/v4"
)

const (
	ExecutorInput = "hpke-encrypt-job-input"
	Output        = "hpke-encrypt-job-output"
	OutputSubject = "key-service"
	Bind          = "bind-key"
	Submit        = "log-access-submit"
	Collect       = "log-access-collect"
	ChallengePath = "/v1/edge/challenge"
	BindPath      = "/v1/edge/bind"
	StatusPath    = "/v1/edge/keys/"
	SubmitPath    = "/v1/edge/log-access/submit"
	CollectPath   = "/v1/edge/log-access/collect"
	Lifetime      = 5 * time.Minute
)

var ErrDenied = errors.New("edge authorization denied")

type Statement struct {
	Subject    string    `json:"subject"`
	Purpose    string    `json:"purpose"`
	KeyID      string    `json:"key_id"`
	Public     []byte    `json:"public_key"`
	Generation uint64    `json:"generation"`
	Expires    time.Time `json:"expires_at"`
}

type Challenge struct {
	Token   string    `json:"token"`
	Expires time.Time `json:"expires_at"`
}

type Request struct {
	Operation   string    `json:"operation"`
	Challenge   Challenge `json:"challenge"`
	Certificate []byte    `json:"certificate"`
	Payload     []byte    `json:"payload"`
	Signature   []byte    `json:"signature"`
}

func (r Request) message() []byte {
	b, _ := json.Marshal([]any{"zeroloop-edge-request-v1", r.Operation, r.Challenge, r.Certificate, r.Payload})
	return b
}

func SignRequest(cert tls.Certificate, operation string, challenge Challenge, payload any) (Request, error) {
	key, ok := cert.PrivateKey.(ed25519.PrivateKey)
	if !ok || len(cert.Certificate) == 0 {
		return Request{}, ErrDenied
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return Request{}, err
	}
	r := Request{Operation: operation, Challenge: challenge, Certificate: cert.Certificate[0], Payload: b}
	r.Signature = ed25519.Sign(key, r.message())
	return r, nil
}

func VerifyRequest(ctx context.Context, roots *x509.CertPool, identity *centeridentity.Authenticator, r Request) (string, error) {
	cert, err := x509.ParseCertificate(r.Certificate)
	if err != nil {
		return "", ErrDenied
	}
	chains, err := cert.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	if err != nil {
		return "", ErrDenied
	}
	p, err := identity.Verify(ctx, tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: chains})
	if err != nil {
		return "", ErrDenied
	}
	key, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok || !ed25519.Verify(key, r.message(), r.Signature) {
		return "", ErrDenied
	}
	return p.Node().ID, nil
}

func LoadPublic(path string) (ed25519.PublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b, _ := pem.Decode(raw)
	if b == nil {
		return nil, ErrDenied
	}
	value, err := x509.ParsePKIXPublicKey(b.Bytes)
	key, ok := value.(ed25519.PublicKey)
	if err != nil || !ok {
		return nil, ErrDenied
	}
	return key, nil
}

type cachedKey struct {
	statement Statement
	public    *ecdh.PublicKey
}

// Directory verifies signed responses and remembers the highest accepted
// generation per subject for the lifetime of the client.
type Directory struct {
	HTTP   *http.Client
	Origin string
	Root   ed25519.PublicKey
	mu     sync.Mutex
	cache  map[string]cachedKey
}

func (d *Directory) Key(ctx context.Context, subject, purpose string) (*ecdh.PublicKey, error) {
	return d.key(ctx, subject, purpose, 0)
}

// Refresh renews a cached statement before its current validity runs out.
func (d *Directory) Refresh(ctx context.Context, subject, purpose string, minValidity time.Duration) error {
	_, err := d.key(ctx, subject, purpose, minValidity)
	return err
}

func (d *Directory) key(ctx context.Context, subject, purpose string, minValidity time.Duration) (*ecdh.PublicKey, error) {
	if !centeridentity.ValidNodeID(subject) {
		return nil, ErrDenied
	}
	index := subject + "/" + purpose
	d.mu.Lock()
	current := d.cache[index]
	d.mu.Unlock()
	if time.Now().Add(minValidity).Before(current.statement.Expires) {
		return current.public, nil
	}
	if d.HTTP == nil || len(d.Root) != ed25519.PublicKeySize {
		return nil, ErrDenied
	}
	var signed string
	if err := Call(ctx, d.HTTP, d.Origin+StatusPath+subject+"/"+purpose, nil, &signed); err != nil {
		return nil, err
	}
	jws, err := jose.ParseSignedCompact(signed, []jose.SignatureAlgorithm{jose.EdDSA})
	if err != nil {
		return nil, ErrDenied
	}
	data, err := jws.Verify(d.Root)
	var st Statement
	if err != nil || json.Unmarshal(data, &st) != nil || st.Subject != subject || st.Purpose != purpose ||
		st.Generation == 0 || st.KeyID != centersecret.KeyID(st.Public) || !time.Now().Before(st.Expires) ||
		st.Expires.After(time.Now().Add(Lifetime+5*time.Second)) {
		return nil, ErrDenied
	}
	key, err := ecdh.X25519().NewPublicKey(st.Public)
	if err != nil {
		return nil, ErrDenied
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	current = d.cache[index]
	if st.Generation < current.statement.Generation ||
		st.Generation == current.statement.Generation && st.KeyID != current.statement.KeyID {
		return nil, ErrDenied
	}
	if d.cache == nil {
		d.cache = make(map[string]cachedKey)
	}
	d.cache[index] = cachedKey{st, key}
	return key, nil
}

func Call(ctx context.Context, httpClient *http.Client, url string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	method := http.MethodGet
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		method, body = http.MethodPost, bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("edge endpoint: HTTP %d", res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(out)
}

func SignedCall(ctx context.Context, client *http.Client, origin, path, op string, cert tls.Certificate, input, output any) error {
	var challenge Challenge
	err := Call(ctx, client, origin+ChallengePath, map[string]string{"operation": op}, &challenge)
	if err != nil {
		return err
	}
	req, err := SignRequest(cert, op, challenge, input)
	if err != nil {
		return err
	}
	return Call(ctx, client, origin+path, req, output)
}
