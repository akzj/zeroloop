package edgeauth

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/gin-gonic/gin"
	jose "github.com/go-jose/go-jose/v4"
)

type ApprovalRelay func(context.Context, string, Request) (any, error)

type Authority struct {
	registry   centeridentity.Registry
	identity   *centeridentity.Authenticator
	roots      *x509.CertPool
	signer     jose.Signer
	path       string
	relay      ApprovalRelay
	mu         sync.Mutex
	keys       map[string]Statement
	challenges map[string]issuedChallenge
}

type issuedChallenge struct {
	Expires   time.Time
	Operation string
	Used      bool
}

func OpenAuthority(path string, registry centeridentity.Registry, roots *x509.CertPool, domain string, key ed25519.PrivateKey, relay ApprovalRelay) (*Authority, error) {
	identity, err := centeridentity.New(registry, centeridentity.Executor, domain)
	if err != nil || len(key) != ed25519.PrivateKeySize || roots == nil {
		return nil, ErrDenied
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: key}, nil)
	if err != nil {
		return nil, err
	}
	a := &Authority{registry: registry, identity: identity, roots: roots, signer: signer, path: path, relay: relay,
		keys: make(map[string]Statement), challenges: make(map[string]issuedChallenge)}
	if err := jsonfile.Read(path, &a.keys); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if a.keys == nil {
		return nil, ErrDenied
	}
	return a, nil
}

func (a *Authority) Publish(subject, purpose string, public []byte) error {
	key, err := ecdh.X25519().NewPublicKey(public)
	if err != nil {
		return ErrDenied
	}
	// X25519 rejects low-order public keys during ECDH.
	probe, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if _, err := probe.ECDH(key); err != nil {
		return ErrDenied
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	index := subject + "/" + purpose
	previous := a.keys[index]
	id := centersecret.KeyID(public)
	if previous.KeyID == id {
		return nil
	}
	a.keys[index] = Statement{Subject: subject, Purpose: purpose, Public: append([]byte(nil), public...), KeyID: id, Generation: previous.Generation + 1}
	if err := jsonfile.Write(a.path, a.keys); err != nil {
		a.keys[index] = previous
		return err
	}
	return nil
}

func (a *Authority) status(ctx context.Context, subject, purpose string) (string, error) {
	issuedAt := time.Now().UTC().Truncate(time.Second)
	if subject != OutputSubject || purpose != Output {
		if purpose != ExecutorInput || !centeridentity.ValidNodeID(subject) {
			return "", ErrDenied
		}
		b, err := a.registry.Binding(ctx, centeridentity.Node{Role: centeridentity.Executor, ID: subject})
		if err != nil || !b.Enabled {
			return "", ErrDenied
		}
	}
	a.mu.Lock()
	st := a.keys[subject+"/"+purpose]
	a.mu.Unlock()
	if st.Generation == 0 {
		return "", ErrDenied
	}
	st.Expires = issuedAt.Add(Lifetime)
	raw, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	signed, err := a.signer.Sign(raw)
	if err != nil {
		return "", err
	}
	return signed.CompactSerialize()
}

func (a *Authority) challenge(operation string) (Challenge, error) {
	if operation != Bind && operation != Submit && operation != Collect {
		return Challenge{}, ErrDenied
	}
	var secret [32]byte
	rand.Read(secret[:])
	token := hex.EncodeToString(secret[:])
	now := time.Now().UTC()
	expiry := now.Add(time.Minute)
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, c := range a.challenges {
		if !now.Before(c.Expires) {
			delete(a.challenges, key)
		}
	}
	if len(a.challenges) >= 20000 {
		return Challenge{}, errors.New("too many pending challenges")
	}
	a.challenges[token] = issuedChallenge{Expires: expiry, Operation: operation}
	return Challenge{Token: token, Expires: expiry}, nil
}

func (a *Authority) check(ctx context.Context, request Request, operation string) (string, error) {
	if request.Operation != operation {
		return "", ErrDenied
	}
	node, err := VerifyRequest(ctx, a.roots, a.identity, request)
	if err != nil {
		return "", ErrDenied
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.challenges[request.Challenge.Token]
	if c.Used || c.Operation != operation || !c.Expires.Equal(request.Challenge.Expires) || !time.Now().Before(c.Expires) {
		return "", ErrDenied
	}
	c.Used = true
	a.challenges[request.Challenge.Token] = c
	return node, nil
}

func (a *Authority) Routes() http.Handler {
	router := gin.New()
	router.RedirectTrailingSlash = false
	router.HandleMethodNotAllowed = true
	router.UseEscapedPath = true
	router.UnescapePathValues = false
	router.NoRoute(gin.WrapF(http.NotFound))
	router.NoMethod(func(c *gin.Context) {
		http.Error(c.Writer, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	})

	status := StatusPath + ":subject/:purpose"
	router.GET(status, a.handleStatus)
	router.HEAD(status, a.handleStatus)
	router.POST(ChallengePath, a.handleChallenge)
	router.POST(BindPath, a.handleSigned(Bind))
	router.POST(SubmitPath, a.handleSigned(Submit))
	router.POST(CollectPath, a.handleSigned(Collect))
	return router
}

func (a *Authority) handleStatus(c *gin.Context) {
	subject, subjectErr := url.PathUnescape(c.Param("subject"))
	purpose, purposeErr := url.PathUnescape(c.Param("purpose"))
	if subjectErr != nil || purposeErr != nil {
		respond(c.Writer, nil, ErrDenied)
		return
	}
	signed, err := a.status(c.Request.Context(), subject, purpose)
	respond(c.Writer, signed, err)
}

func (a *Authority) handleChallenge(c *gin.Context) {
	var input struct{ Operation string }
	if !decodeRequest(c, &input) {
		return
	}
	challenge, err := a.challenge(input.Operation)
	respond(c.Writer, challenge, err)
}

func (a *Authority) handleSigned(operation string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var request Request
		if !decodeRequest(c, &request) {
			return
		}
		ctx := c.Request.Context()
		node, err := a.check(ctx, request, operation)
		if err != nil {
			respond(c.Writer, nil, err)
			return
		}
		if operation == Bind {
			var public []byte
			err := json.Unmarshal(request.Payload, &public)
			if err == nil {
				err = a.Publish(node, ExecutorInput, public)
			}
			respond(c.Writer, struct{}{}, err)
			return
		}
		if a.relay == nil {
			respond(c.Writer, nil, errors.New("approval API unavailable"))
			return
		}
		result, err := a.relay(ctx, node, request)
		respond(c.Writer, result, err)
	}
}

func decodeRequest(c *gin.Context, out any) bool {
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(c.Writer, "invalid request", http.StatusBadRequest)
		return false
	}
	return true
}

func respond(w http.ResponseWriter, value any, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		if errors.Is(err, ErrDenied) {
			http.Error(w, "denied", http.StatusForbidden)
		} else {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

type InternalClient struct {
	Origin string
	HTTP   *http.Client
}

func NewInternalClient(socket string) *InternalClient {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return &InternalClient{Origin: "http://enrollment", HTTP: &http.Client{Transport: tr, Timeout: 12 * time.Second}}
}

func Connect(socket, network string) (*InternalClient, error) {
	if (socket == "") == (network == "") {
		return nil, errors.New("configure exactly one Enrollment socket or network config")
	}
	if network == "" {
		return NewInternalClient(socket), nil
	}
	origin, client, err := centerservicetls.Dial(network, 12*time.Second)
	if err != nil {
		return nil, err
	}
	return &InternalClient{Origin: origin, HTTP: client}, nil
}
