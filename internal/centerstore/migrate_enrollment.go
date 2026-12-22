package centerstore

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/akzj/zeroloop/internal/jsonfile"
)

// ImportEnrollment extracts node bindings from a trusted, offline Store
// backup. The authority owns the destination and must be stopped. Historical
// enrollment tokens and all job, workflow and policy data stay out of it.
func ImportEnrollment(source, destination string) error {
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		return ErrConflict
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	var legacy snapshot
	if err := json.Unmarshal(raw, &legacy); err != nil || !legacy.valid() {
		return ErrInvalid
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
		return ErrInvalid
	}
	return jsonfile.Write(destination, nodes)
}
