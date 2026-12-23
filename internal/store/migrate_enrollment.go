package store

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// ImportEnrollment extracts node bindings from a trusted, offline Store
// backup. The authority owns the destination and must be stopped. Historical
// enrollment tokens and all job, workflow and policy data stay out of it.
func ImportEnrollment(source, destination string) error {
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		return storeprotocol.ErrConflict
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	var legacy snapshot
	if err := json.Unmarshal(raw, &legacy); err != nil || !legacy.valid() {
		return storeprotocol.ErrInvalid
	}

	nodes := snapshot{
		Version: snapshotVersion, Executors: legacy.Executors, Audit: legacy.Audit,
		NodeKeys: legacy.NodeKeys, Workers: legacy.Workers, WorkerKeys: legacy.WorkerKeys,
		WorkerSignKeys: legacy.WorkerSignKeys, Invitations: make(map[string]Invitation),
	}
	for id, i := range legacy.Invitations {
		rand.Read(i.Spec.TokenHash[:])
		i.Spec.ExpiresAt = time.Unix(1, 0).UTC()
		i.Certificate = nil
		nodes.Invitations[id] = i
	}
	if !nodes.valid() {
		return storeprotocol.ErrInvalid
	}
	return jsonfile.Write(destination, nodes)
}

// ReadEnrollmentBindings is an offline export from the former combined Store.
// It exports bindings only, without transferring active invitations.
func ReadEnrollmentBindings(source string) ([]enrollmentprotocol.ImportedNode, error) {
	raw, err := os.ReadFile(source)
	if err != nil {
		return nil, err
	}
	var old snapshot
	if err := json.Unmarshal(raw, &old); err != nil || !old.valid() {
		return nil, storeprotocol.ErrInvalid
	}
	nodes := make([]enrollmentprotocol.ImportedNode, 0, len(old.Executors)+len(old.Workers))
	for id, record := range old.Executors {
		key, ok := old.NodeKeys[id]
		if !ok {
			continue
		}
		nodes = append(nodes, enrollmentprotocol.ImportedNode{TLSHash: key,
			Route: centeridentity.NodeRoute{ID: id, Role: centeridentity.Executor, State: centeridentity.NodeRouteState(record.State), ExecutorName: record.Name}})
	}
	for id, record := range old.Workers {
		key := old.WorkerKeys[id]
		nodes = append(nodes, enrollmentprotocol.ImportedNode{TLSHash: key,
			Route: centeridentity.NodeRoute{ID: id, Role: centeridentity.Worker, State: centeridentity.NodeRouteState(record.State),
				WorkerTLSHash: key[:], WorkerSignKey: old.WorkerSignKeys[id]}})
	}
	return nodes, nil
}
