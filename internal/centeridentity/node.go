// Package centeridentity separates verified node identity from application authorization.
package centeridentity

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/url"
	"regexp"
	"time"
)

type Role string

const (
	Executor Role = "executor"
	Worker   Role = "worker"
)

var (
	ErrDenied      = errors.New("node identity is not permitted")
	ErrUnavailable = errors.New("node identity registry unavailable")
	identifier     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	domain         = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,127}$`)
)

// ValidNodeID reports whether an ID is valid in a node certificate URI.
func ValidNodeID(id string) bool { return identifier.MatchString(id) }

type Node struct {
	Role Role
	ID   string
}

type Binding struct {
	Node          Node
	PublicKeyHash [sha256.Size]byte
	Enabled       bool
}

// Registry must return current state from the authoritative enrollment domain;
// an unknown, disabled or revoked record must not yield an enabled binding.
type Registry interface {
	Binding(context.Context, Node) (Binding, error)
}

type Authenticator struct {
	registry    Registry
	role        Role
	trustDomain string
}

type Principal struct {
	node                Node
	hash                [sha256.Size]byte
	notBefore, notAfter time.Time
	issuer              *Authenticator
}

func (p Principal) Node() Node { return p.node }

func New(registry Registry, role Role, trustDomain string) (*Authenticator, error) {
	if registry == nil || (role != Executor && role != Worker) || !domain.MatchString(trustDomain) {
		return nil, ErrDenied
	}
	return &Authenticator{registry: registry, role: role, trustDomain: trustDomain}, nil
}

// Verify uses the peer leaf that TLS already verified for ClientAuth against
// the ingress role's dedicated CA pool. It still requires the independent
// node binding, canonical URI and role. A CA signature alone is not admission.
func (a *Authenticator) Verify(ctx context.Context, state tls.ConnectionState) (Principal, error) {
	if len(state.PeerCertificates) == 0 || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return Principal{}, ErrDenied
	}
	leaf := state.PeerCertificates[0]
	if leaf == nil || state.VerifiedChains[0][0] == nil || !leaf.Equal(state.VerifiedChains[0][0]) || leaf.IsCA || len(leaf.URIs) != 1 {
		return Principal{}, ErrDenied
	}
	u := leaf.URIs[0]
	if u == nil {
		return Principal{}, ErrDenied
	}
	prefix := "/" + string(a.role) + "/"
	if len(u.Path) <= len(prefix) || u.Path[:len(prefix)] != prefix {
		return Principal{}, ErrDenied
	}
	id := u.Path[len(prefix):]
	expected := (&url.URL{Scheme: "spiffe", Host: a.trustDomain, Path: prefix + id}).String()
	if !ValidNodeID(id) || u.String() != expected || u.RawPath != "" {
		return Principal{}, ErrDenied
	}
	p := Principal{node: Node{Role: a.role, ID: id}, hash: PublicKeyHash(leaf), notBefore: leaf.NotBefore, notAfter: leaf.NotAfter, issuer: a}
	if err := a.Recheck(ctx, p); err != nil {
		return Principal{}, err
	}
	return p, nil
}

// Recheck is for application ingress and egress. Registry errors and expired
// connections fail closed; a cached successful handshake is not authorization.
func (a *Authenticator) Recheck(ctx context.Context, p Principal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	if p.issuer != a || now.Before(p.notBefore) || !now.Before(p.notAfter) {
		return ErrDenied
	}
	b, err := a.registry.Binding(ctx, p.node)
	if err != nil {
		return ErrUnavailable
	}
	if !p.matches(b, time.Now()) {
		return ErrDenied
	}
	return nil
}

func (p Principal) matches(b Binding, now time.Time) bool {
	return p.issuer != nil && !now.Before(p.notBefore) && now.Before(p.notAfter) && b.Enabled && b.Node == p.node && b.PublicKeyHash == p.hash
}

func PublicKeyHash(leaf *x509.Certificate) [sha256.Size]byte {
	return sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
}
