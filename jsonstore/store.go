// Package jsonstore implements both zeroloop storage interfaces with one file.
package jsonstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/akzj/zeroloop"
)

const formatVersion = 1

// Store owns a single JSON file. Use one instance and one writer process per file.
type Store struct {
	path string
	mu   sync.Mutex
}

type database struct {
	Version    int                                                   `json:"version"`
	Workspaces map[zeroloop.WorkspaceID]map[zeroloop.AgentID]*record `json:"workspaces"`
}

type record struct {
	zeroloop.AgentRecord
	LastSequence zeroloop.EventSeq      `json:"last_sequence"`
	Pending      []zeroloop.QueuedEvent `json:"pending,omitempty"`
	Seen         map[string]receipt     `json:"seen,omitempty"`
}

type receipt struct {
	Sequence    zeroloop.EventSeq `json:"sequence"`
	Fingerprint string            `json:"fingerprint"`
}

var (
	_ zeroloop.Store   = (*Store)(nil)
	_ zeroloop.Mailbox = (*Store)(nil)
)

// Open validates an existing data file or creates an empty one. Its directory
// must already exist. Invalid data is returned as an error.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: empty JSON path", zeroloop.ErrInvalid)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	store := &Store{path: absolute}
	data, err := store.read()
	if errors.Is(err, os.ErrNotExist) {
		data = &database{
			Version:    formatVersion,
			Workspaces: make(map[zeroloop.WorkspaceID]map[zeroloop.AgentID]*record),
		}
		err = store.write(data)
	}
	if err != nil {
		return nil, err
	}
	for _, workspace := range data.Workspaces {
		if workspace == nil {
			return nil, fmt.Errorf("invalid workspace in %s", absolute)
		}
		for _, agent := range workspace {
			if !validRecord(agent) {
				return nil, fmt.Errorf("invalid agent in %s", absolute)
			}
		}
	}
	return store, nil
}

func validRecord(agent *record) bool {
	if agent == nil || agent.Revision == 0 || agent.Checkpoint.ConsumedThrough > agent.LastSequence {
		return false
	}
	if zeroloop.EventSeq(len(agent.Pending)) != agent.LastSequence-agent.Checkpoint.ConsumedThrough {
		return false
	}
	for i, event := range agent.Pending {
		if event.Seq != agent.Checkpoint.ConsumedThrough+zeroloop.EventSeq(i)+1 ||
			agent.Seen[event.ID].Sequence != event.Seq {
			return false
		}
	}
	return true
}

func (s *Store) CreateWorkspace(ctx context.Context, id zeroloop.WorkspaceID) error {
	return s.change(ctx, func(data *database) error {
		if _, exists := data.Workspaces[id]; exists {
			return zeroloop.ErrExists
		}
		data.Workspaces[id] = make(map[zeroloop.AgentID]*record)
		return nil
	})
}

func (s *Store) CreateAgent(ctx context.Context, ref zeroloop.AgentRef, initial zeroloop.Checkpoint) error {
	return s.change(ctx, func(data *database) error {
		workspace, ok := data.Workspaces[ref.WorkspaceID]
		if !ok {
			return zeroloop.ErrNotFound
		}
		if _, exists := workspace[ref.AgentID]; exists {
			return zeroloop.ErrExists
		}
		workspace[ref.AgentID] = &record{AgentRecord: zeroloop.AgentRecord{
			Revision: 1, Checkpoint: initial,
		}}
		return nil
	})
}

func (s *Store) Load(ctx context.Context, ref zeroloop.AgentRef) (zeroloop.AgentRecord, error) {
	data, err := s.load(ctx)
	if err != nil {
		return zeroloop.AgentRecord{}, err
	}
	agent, err := data.agent(ref)
	if err != nil {
		return zeroloop.AgentRecord{}, err
	}
	return agent.AgentRecord, nil
}

func (s *Store) Commit(ctx context.Context, ref zeroloop.AgentRef, expected zeroloop.Revision, next zeroloop.Checkpoint) (zeroloop.Revision, error) {
	var revision zeroloop.Revision
	err := s.change(ctx, func(data *database) error {
		agent, err := data.agent(ref)
		if err != nil {
			return err
		}
		if agent.Revision != expected || next.ConsumedThrough < agent.Checkpoint.ConsumedThrough ||
			next.ConsumedThrough > agent.LastSequence {
			return zeroloop.ErrConflict
		}
		agent.Checkpoint = next
		revision = expected + 1
		agent.Revision = revision
		firstUnread := 0
		for firstUnread < len(agent.Pending) && agent.Pending[firstUnread].Seq <= next.ConsumedThrough {
			firstUnread++
		}
		agent.Pending = agent.Pending[firstUnread:]
		return nil
	})
	if err != nil {
		return 0, err
	}
	return revision, nil
}

func (s *Store) ListAgents(ctx context.Context) ([]zeroloop.AgentRef, error) {
	data, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	var refs []zeroloop.AgentRef
	for workspace, agents := range data.Workspaces {
		for id := range agents {
			refs = append(refs, zeroloop.AgentRef{WorkspaceID: workspace, AgentID: id})
		}
	}
	return refs, nil
}

func (s *Store) Append(ctx context.Context, ref zeroloop.AgentRef, event zeroloop.Event) (zeroloop.EventSeq, error) {
	encoded, err := json.Marshal(event)
	if err != nil {
		return 0, err
	}
	hash := sha256.Sum256(encoded)
	fingerprint := hex.EncodeToString(hash[:])
	var sequence zeroloop.EventSeq
	err = s.change(ctx, func(data *database) error {
		agent, err := data.agent(ref)
		if err != nil {
			return err
		}
		if previous, exists := agent.Seen[event.ID]; exists {
			if previous.Fingerprint != fingerprint {
				return zeroloop.ErrConflict
			}
			sequence = previous.Sequence
			return errUnchanged
		}
		agent.LastSequence++
		sequence = agent.LastSequence
		agent.Pending = append(agent.Pending, zeroloop.QueuedEvent{Seq: sequence, Event: event})
		if agent.Seen == nil {
			agent.Seen = make(map[string]receipt)
		}
		agent.Seen[event.ID] = receipt{Sequence: sequence, Fingerprint: fingerprint}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return sequence, nil
}

func (s *Store) ReadAfter(ctx context.Context, ref zeroloop.AgentRef, consumed zeroloop.EventSeq) ([]zeroloop.QueuedEvent, error) {
	data, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	agent, err := data.agent(ref)
	if err != nil {
		return nil, err
	}
	index, found := slices.BinarySearchFunc(agent.Pending, consumed, compareSequence)
	if found {
		index++
	}
	return agent.Pending[index:], nil
}

func compareSequence(event zeroloop.QueuedEvent, seq zeroloop.EventSeq) int {
	if event.Seq < seq {
		return -1
	}
	if event.Seq > seq {
		return 1
	}
	return 0
}

func (data *database) agent(ref zeroloop.AgentRef) (*record, error) {
	agent := data.Workspaces[ref.WorkspaceID][ref.AgentID]
	if agent == nil {
		return nil, zeroloop.ErrNotFound
	}
	return agent, nil
}

func (s *Store) load(ctx context.Context) (*database, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.read()
}

var errUnchanged = errors.New("data unchanged")

func (s *Store) change(ctx context.Context, mutate func(*database) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := s.read()
	if err != nil {
		return err
	}
	if err := mutate(data); errors.Is(err, errUnchanged) {
		return nil
	} else if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.write(data)
}
