package store

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// ApplyNodeRoutes atomically installs an Enrollment snapshot. Older revisions
// cannot replace accepted state and existing identities never change owners.
func (j *JSON) ApplyNodeRoutes(ctx context.Context, q centeridentity.RouteSnapshot) (struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	result := struct{}{}
	if err := j.check(ctx); err != nil {
		return result, err
	}
	if q.Nodes == nil {
		return result, storeprotocol.ErrInvalid
	}
	nodes := make([]centeridentity.NodeRoute, len(q.Nodes))
	copy(nodes, q.Nodes)
	slices.SortFunc(nodes, func(a, b centeridentity.NodeRoute) int { return strings.Compare(a.ID, b.ID) })
	raw, err := json.Marshal(nodes)
	if err != nil {
		return result, storeprotocol.ErrInvalid
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	if j.state.RouteRevision != nil {
		if q.Revision < *j.state.RouteRevision {
			return result, storeprotocol.ErrFenced
		}
		if q.Revision == *j.state.RouteRevision {
			if digest != j.state.RouteDigest {
				return result, storeprotocol.ErrConflict
			}
			return result, nil
		}
	}
	next := j.state
	next.Workers = cloneWorkers(next.Workers)
	next.WorkerKeys = cloneWorkerKeys(next.WorkerKeys)
	next.WorkerSignKeys = cloneByteMap(next.WorkerSignKeys)
	seen := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		if !centeridentity.ValidNodeID(node.ID) || seen[node.ID] {
			return result, storeprotocol.ErrInvalid
		}
		seen[node.ID] = true
		switch node.Role {
		case centeridentity.Worker:
			state := storeprotocol.WorkerActive
			if node.State == centeridentity.RouteRevoked {
				state = storeprotocol.WorkerRevoked
			} else if node.State != centeridentity.RouteActive {
				return result, storeprotocol.ErrInvalid
			}
			if len(node.WorkerTLSHash) != 32 || [32]byte(node.WorkerTLSHash) == ([32]byte{}) || (len(node.WorkerSignKey) != 0 && len(node.WorkerSignKey) != ed25519.PublicKeySize) {
				return result, storeprotocol.ErrInvalid
			}
			pin := [32]byte(node.WorkerTLSHash)
			if old := next.Workers[node.ID]; old.ID != "" &&
				(next.WorkerKeys[node.ID] != pin || old.State == storeprotocol.WorkerRevoked && state != storeprotocol.WorkerRevoked) {
				return result, storeprotocol.ErrConflict
			}
			if key := next.WorkerSignKeys[node.ID]; len(key) != 0 && !subtleEqualBytes(key, node.WorkerSignKey) {
				return result, storeprotocol.ErrConflict
			}
			next.Workers[node.ID] = storeprotocol.Worker{ID: node.ID, State: state}
			next.WorkerKeys[node.ID] = pin
			if len(node.WorkerSignKey) != 0 {
				next.WorkerSignKeys[node.ID] = append([]byte(nil), node.WorkerSignKey...)
			}
		case centeridentity.Executor:
			if !validName.MatchString(node.ExecutorName) ||
				(node.State != centeridentity.RouteActive && node.State != centeridentity.RouteRevoked && node.State != centeridentity.RouteDeregistered) {
				return result, storeprotocol.ErrInvalid
			}
		default:
			return result, storeprotocol.ErrInvalid
		}
	}
	for id := range j.state.RouteIDs {
		if !seen[id] {
			return result, storeprotocol.ErrConflict
		}
	}
	// Free names held by existing routes first. When rebuilding an empty
	// projection, record deregistered names before their current holders.
	for stage := range 3 {
		for _, node := range nodes {
			if node.Role != centeridentity.Executor {
				continue
			}
			prior, found := j.state.Executors[node.ID]
			switch stage {
			case 0:
				if !found {
					continue
				}
			case 1:
				if found || node.State != centeridentity.RouteDeregistered {
					continue
				}
			case 2:
				if found || node.State == centeridentity.RouteDeregistered {
					continue
				}
			}
			state := storeprotocol.ExecutorState(node.State)
			if found && (prior.Name != node.ExecutorName || prior.State == storeprotocol.Deregistered && state != storeprotocol.Deregistered ||
				prior.State == storeprotocol.Revoked && state == storeprotocol.Active) {
				return result, storeprotocol.ErrConflict
			}
			if !found {
				prior = storeprotocol.Executor{ID: node.ID, Name: node.ExecutorName, State: storeprotocol.Active}
				next = recordNode(next, prior, "enrollment", storeprotocol.Registered, j.now())
			}
			if prior.State == state {
				continue
			}
			action := storeprotocol.AccessRevoked
			if state == storeprotocol.Deregistered {
				action = storeprotocol.RegistrationGone
			}
			prior.State = state
			next = recordNode(next, prior, "enrollment", action, j.now())
		}
	}
	next.RouteRevision, next.RouteDigest, next.RouteIDs = &q.Revision, digest, seen
	if !next.valid() {
		return result, storeprotocol.ErrConflict
	}
	return result, j.publish(next)
}
