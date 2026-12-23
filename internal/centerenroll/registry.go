package centerenroll

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	contract "github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/jsonfile"
)

type storedNode struct {
	Sequence     uint64                   `json:"sequence"`
	Route        centeridentity.NodeRoute `json:"route"`
	TLSHash      [32]byte                 `json:"tls_hash"`
	RegisteredBy string                   `json:"registered_by"`
	RevokedBy    string                   `json:"revoked_by,omitempty"`
	RevokedAt    time.Time                `json:"revoked_at,omitzero"`
}

type invitation struct {
	ID          string
	Target      centeridentity.Node
	Name        string
	Token       [32]byte
	Expires     time.Time
	Actor       string
	Certificate []byte `json:",omitempty"`
}

type registryState struct {
	Version     int                   `json:"version"`
	Revision    uint64                `json:"revision"`
	Nodes       map[string]storedNode `json:"nodes"`
	Invitations map[string]invitation `json:"invitations"`
}

type JSONRegistry struct {
	mu     sync.Mutex
	path   string
	state  registryState
	failed bool
}

const registryVersion = 2

var executorName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func OpenRegistry(path string) (*JSONRegistry, error) {
	state := registryState{Version: registryVersion, Nodes: make(map[string]storedNode), Invitations: make(map[string]invitation)}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &JSONRegistry{path: path, state: state}, nil
	}
	if err != nil {
		return nil, err
	}
	var loaded registryState
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&loaded); err != nil || !json.Valid(raw) || loaded.Version != registryVersion ||
		loaded.Nodes == nil || loaded.Invitations == nil || loaded.Revision < uint64(len(loaded.Nodes)) {
		return nil, contract.ErrInvalid
	}
	sequences := make(map[uint64]bool, len(loaded.Nodes))
	for id, node := range loaded.Nodes {
		if node.Sequence == 0 || node.Sequence > loaded.Revision || sequences[node.Sequence] || !validStoredNode(id, node) {
			return nil, contract.ErrInvalid
		}
		sequences[node.Sequence] = true
	}
	for id, inv := range loaded.Invitations {
		if id != inv.ID || !validInvitation(inv) {
			return nil, contract.ErrInvalid
		}
		if len(inv.Certificate) != 0 && !matchesCertificate(inv.Certificate, loaded.Nodes[inv.Target.ID].TLSHash) {
			return nil, contract.ErrInvalid
		}
	}
	return &JSONRegistry{path: path, state: loaded}, nil
}

func validStoredNode(id string, node storedNode) bool {
	route := node.Route
	if id != route.ID || !centeridentity.ValidNodeID(id) || node.TLSHash == ([32]byte{}) {
		return false
	}
	switch route.Role {
	case centeridentity.Worker:
		return (route.State == centeridentity.RouteActive || route.State == centeridentity.RouteRevoked) &&
			bytes.Equal(route.WorkerTLSHash, node.TLSHash[:]) &&
			(len(route.WorkerSignKey) == ed25519.PublicKeySize || len(route.WorkerSignKey) == 0)
	case centeridentity.Executor:
		return executorName.MatchString(route.ExecutorName) && (route.State == centeridentity.RouteActive ||
			route.State == centeridentity.RouteRevoked || route.State == centeridentity.RouteDeregistered)
	}
	return false
}

func validInvitation(i invitation) bool {
	return centeridentity.ValidNodeID(i.ID) && centeridentity.ValidNodeID(i.Target.ID) &&
		i.Actor != "" && len(i.Actor) <= 255 && i.Token != ([32]byte{}) && !i.Expires.IsZero() &&
		(i.Target.Role == centeridentity.Worker && i.Name == "" || i.Target.Role == centeridentity.Executor && executorName.MatchString(i.Name))
}

func (r *JSONRegistry) check(ctx context.Context) error {
	if r.failed {
		return contract.ErrUnavailable
	}
	return ctx.Err()
}

func (r *JSONRegistry) commit(next registryState) error {
	if err := jsonfile.Write(r.path, next); err != nil {
		// The durable replacement may have completed before a directory sync error.
		r.failed = true
		return contract.ErrUnavailable
	}
	r.state = next
	return nil
}

func (r *JSONRegistry) CreateExecutorInvite(ctx context.Context, actor string, s contract.InvitationSpec) error {
	return r.invite(ctx, invitation{ID: s.ID, Target: centeridentity.Node{Role: centeridentity.Executor, ID: s.ExecutorID},
		Name: s.Name, Token: s.TokenHash, Expires: s.ExpiresAt, Actor: actor})
}

func (r *JSONRegistry) CreateWorkerInvite(ctx context.Context, actor string, s contract.WorkerInvitationSpec) error {
	return r.invite(ctx, invitation{ID: s.ID, Target: centeridentity.Node{Role: centeridentity.Worker, ID: s.WorkerID},
		Token: s.TokenHash, Expires: s.ExpiresAt, Actor: actor})
}

func (r *JSONRegistry) invite(ctx context.Context, i invitation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return err
	}
	now := time.Now()
	if !validInvitation(i) || !now.Before(i.Expires) || i.Expires.After(now.Add(15*time.Minute)) {
		return contract.ErrInvalid
	}
	if r.state.Nodes[i.Target.ID].Route.ID != "" || r.nameInUse(i.Name) {
		return contract.ErrConflict
	}
	for id, entry := range r.state.Invitations {
		if id == i.ID || entry.Target.ID == i.Target.ID ||
			i.Name != "" && entry.Name == i.Name && now.Before(entry.Expires) {
			return contract.ErrConflict
		}
	}
	next := r.state
	next.Invitations = maps.Clone(next.Invitations)
	next.Invitations[i.ID] = i
	return r.commit(next)
}

func (r *JSONRegistry) nameInUse(name string) bool {
	if name == "" {
		return false
	}
	for _, node := range r.state.Nodes {
		if node.Route.ExecutorName == name && node.Route.State != centeridentity.RouteDeregistered {
			return true
		}
	}
	return false
}

func (r *JSONRegistry) RedeemExecutorInvite(ctx context.Context, id string, token, key [32]byte) (contract.Executor, error) {
	node, err := r.redeem(ctx, centeridentity.Executor, id, token, key, nil)
	return contract.Executor{ID: node.ID, Name: node.ExecutorName, State: contract.ExecutorState(node.State)}, err
}

func (r *JSONRegistry) RedeemWorkerInvite(ctx context.Context, id string, token, key [32]byte, sign ed25519.PublicKey) (contract.Worker, error) {
	if len(sign) != ed25519.PublicKeySize {
		return contract.Worker{}, contract.ErrInvalid
	}
	node, err := r.redeem(ctx, centeridentity.Worker, id, token, key, sign)
	return contract.Worker{ID: node.ID, State: contract.WorkerState(node.State)}, err
}

func (r *JSONRegistry) checkedInvite(role centeridentity.Role, id string, token [32]byte) (invitation, error) {
	i := r.state.Invitations[id]
	if i.Target.Role != role || !time.Now().Before(i.Expires) || subtle.ConstantTimeCompare(i.Token[:], token[:]) != 1 {
		return invitation{}, contract.ErrFenced
	}
	return i, nil
}

func (r *JSONRegistry) redeem(ctx context.Context, role centeridentity.Role, id string, token, key [32]byte, sign ed25519.PublicKey) (centeridentity.NodeRoute, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return centeridentity.NodeRoute{}, err
	}
	i, err := r.checkedInvite(role, id, token)
	if err != nil || key == ([32]byte{}) {
		return centeridentity.NodeRoute{}, contract.ErrFenced
	}
	if prior := r.state.Nodes[i.Target.ID]; prior.Route.ID != "" {
		if prior.Route.State != centeridentity.RouteActive || prior.TLSHash != key || !bytes.Equal(prior.Route.WorkerSignKey, sign) {
			return centeridentity.NodeRoute{}, contract.ErrFenced
		}
		return prior.Route, nil
	}
	if r.nameInUse(i.Name) {
		return centeridentity.NodeRoute{}, contract.ErrConflict
	}
	node := centeridentity.NodeRoute{ID: i.Target.ID, Role: role, State: centeridentity.RouteActive, ExecutorName: i.Name}
	if role == centeridentity.Worker {
		node.WorkerTLSHash = bytes.Clone(key[:])
		node.WorkerSignKey = bytes.Clone(sign)
	}
	next := r.state
	next.Revision++
	next.Nodes = maps.Clone(next.Nodes)
	next.Nodes[node.ID] = storedNode{Sequence: next.Revision, Route: node, TLSHash: key, RegisteredBy: i.Actor}
	return node, r.commit(next)
}

func (r *JSONRegistry) PublishExecutorCertificate(ctx context.Context, id string, token, key [32]byte, candidate []byte) ([]byte, error) {
	return r.publishCertificate(ctx, centeridentity.Executor, id, token, key, candidate)
}

func (r *JSONRegistry) PublishWorkerCertificate(ctx context.Context, id string, token, key [32]byte, candidate []byte) ([]byte, error) {
	return r.publishCertificate(ctx, centeridentity.Worker, id, token, key, candidate)
}

func matchesCertificate(der []byte, key [32]byte) bool {
	if len(der) == 0 || len(der) > 8192 || key == ([32]byte{}) {
		return false
	}
	cert, err := x509.ParseCertificate(der)
	return err == nil && !cert.IsCA && centeridentity.PublicKeyHash(cert) == key
}

func (r *JSONRegistry) publishCertificate(ctx context.Context, role centeridentity.Role, id string, token, key [32]byte, candidate []byte) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	i, err := r.checkedInvite(role, id, token)
	node := r.state.Nodes[i.Target.ID]
	if err != nil || node.Route.State != centeridentity.RouteActive || node.TLSHash != key {
		return nil, contract.ErrFenced
	}
	if len(i.Certificate) != 0 {
		return bytes.Clone(i.Certificate), nil
	}
	if len(candidate) == 0 {
		return nil, contract.ErrNotFound
	}
	if !matchesCertificate(candidate, key) {
		return nil, contract.ErrInvalid
	}
	next := r.state
	next.Invitations = maps.Clone(next.Invitations)
	i.Certificate = bytes.Clone(candidate)
	next.Invitations[id] = i
	if err := r.commit(next); err != nil {
		return nil, err
	}
	return bytes.Clone(i.Certificate), nil
}

func (r *JSONRegistry) Revoke(ctx context.Context, node centeridentity.Node, actor string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return err
	}
	if actor == "" || len(actor) > 255 {
		return contract.ErrInvalid
	}
	record := r.state.Nodes[node.ID]
	if record.Route.ID == "" || record.Route.Role != node.Role {
		return contract.ErrNotFound
	}
	if record.Route.State != centeridentity.RouteActive {
		return nil
	}
	record.Route.State, record.RevokedBy, record.RevokedAt = centeridentity.RouteRevoked, actor, time.Now().UTC()
	next := r.state
	next.Revision++
	next.Nodes = maps.Clone(next.Nodes)
	record.Sequence = next.Revision
	next.Nodes[node.ID] = record
	return r.commit(next)
}

func (r *JSONRegistry) Binding(ctx context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return centeridentity.Binding{}, err
	}
	record := r.state.Nodes[node.ID]
	if record.Route.Role != node.Role {
		return centeridentity.Binding{Node: node}, nil
	}
	return centeridentity.Binding{Node: node, PublicKeyHash: record.TLSHash,
		Enabled: record.Route.State == centeridentity.RouteActive}, nil
}

// NodeRouteChanges returns each changed node's latest state in sequence order.
func (r *JSONRegistry) NodeRouteChanges(ctx context.Context, after uint64) ([]centeridentity.RouteChange, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	if after > r.state.Revision {
		return nil, contract.ErrConflict
	}
	changed := make([]storedNode, 0)
	for _, record := range r.state.Nodes {
		if record.Sequence > after {
			changed = append(changed, record)
		}
	}
	slices.SortFunc(changed, func(a, b storedNode) int { return cmp.Compare(a.Sequence, b.Sequence) })
	limit := min(len(changed), centeridentity.RouteChangePageSize)
	out := make([]centeridentity.RouteChange, 0, limit)
	for _, record := range changed[:limit] {
		route := record.Route
		route.WorkerTLSHash, route.WorkerSignKey = bytes.Clone(route.WorkerTLSHash), bytes.Clone(route.WorkerSignKey)
		out = append(out, centeridentity.RouteChange{Sequence: record.Sequence, Node: route})
	}
	return out, nil
}

func ImportRegistry(path string, nodes []contract.ImportedNode) error {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return contract.ErrConflict
	}
	state := registryState{Version: registryVersion, Revision: uint64(len(nodes)), Nodes: make(map[string]storedNode, len(nodes)), Invitations: make(map[string]invitation)}
	ordered := slices.Clone(nodes)
	slices.SortStableFunc(ordered, func(a, b contract.ImportedNode) int {
		if (a.Route.State == centeridentity.RouteDeregistered) == (b.Route.State == centeridentity.RouteDeregistered) {
			return 0
		}
		if a.Route.State == centeridentity.RouteDeregistered {
			return -1
		}
		return 1
	})
	for i, node := range ordered {
		id := node.Route.ID
		record := storedNode{Sequence: uint64(i + 1), Route: node.Route, TLSHash: node.TLSHash, RegisteredBy: "offline-import"}
		if _, exists := state.Nodes[id]; exists || !validStoredNode(id, record) {
			return contract.ErrInvalid
		}
		state.Nodes[id] = record
	}
	return jsonfile.Write(path, state)
}
