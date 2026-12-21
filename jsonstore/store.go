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
	"time"

	"github.com/akzj/zeroloop/checkpoint"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/mailbox"
	"github.com/akzj/zeroloop/protocol"
)

const formatVersion = 2

// Store owns one JSON snapshot. Use one instance and one writer process per file.
type Store struct {
	path   string
	memory []byte // used instead of a file when path is empty
	mu     sync.Mutex
	status statusIndex
}

type database struct {
	Version    int                                                   `json:"version"`
	Workspaces map[protocol.WorkspaceID]map[protocol.AgentID]*record `json:"workspaces"`
}

type record struct {
	checkpoint.AgentRecord
	History      []history.Entry        `json:"history,omitempty"`
	LastSequence protocol.EventSeq      `json:"last_sequence"`
	Pending      []protocol.QueuedEvent `json:"pending,omitempty"`
	Seen         map[string]receipt     `json:"seen,omitempty"`
}

type receipt struct {
	Sequence    protocol.EventSeq `json:"sequence"`
	Fingerprint string            `json:"fingerprint"`
}

var (
	_ checkpoint.Store = (*Store)(nil)
	_ mailbox.Mailbox  = (*Store)(nil)
)

// NewMemory uses the same checkpoint and mailbox contracts without opening
// or writing files. The snapshot is isolated to this Store and is not durable.
func NewMemory() *Store {
	return &Store{memory: fmt.Appendf(nil, `{"version":%d,"workspaces":{}}`, formatVersion)}
}

// Open validates an existing data file or creates an empty one. Its directory
// must already exist. Invalid data is returned as an error.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: empty JSON path", protocol.ErrInvalid)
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
			Workspaces: make(map[protocol.WorkspaceID]map[protocol.AgentID]*record),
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
	if data.Version != formatVersion {
		data.Version = formatVersion
		if err := store.write(data); err != nil {
			return nil, err
		}
	}
	return store, nil
}

func validRecord(agent *record) bool {
	if agent == nil || agent.Revision == 0 || agent.Checkpoint.ConsumedThrough > agent.LastSequence ||
		agent.Checkpoint.HistoryThrough != history.Seq(len(agent.History)) {
		return false
	}
	if protocol.EventSeq(len(agent.Pending)) != agent.LastSequence-agent.Checkpoint.ConsumedThrough {
		return false
	}
	for i, item := range agent.History {
		if item.Seq != history.Seq(i)+1 {
			return false
		}
	}
	for i, event := range agent.Pending {
		if event.Seq != agent.Checkpoint.ConsumedThrough+protocol.EventSeq(i)+1 ||
			agent.Seen[event.ID].Sequence != event.Seq {
			return false
		}
	}
	return true
}

func (s *Store) CreateWorkspace(ctx context.Context, id protocol.WorkspaceID) error {
	return s.change(ctx, func(data *database) error {
		if _, exists := data.Workspaces[id]; exists {
			return protocol.ErrExists
		}
		data.Workspaces[id] = make(map[protocol.AgentID]*record)
		return nil
	})
}

func (s *Store) CreateAgent(ctx context.Context, ref protocol.AgentRef, initial checkpoint.Checkpoint) error {
	if initial.HistoryThrough != 0 || initial.ConsumedThrough != 0 {
		return protocol.ErrInvalid
	}
	return s.change(ctx, func(data *database) error {
		workspace, ok := data.Workspaces[ref.WorkspaceID]
		if !ok {
			return protocol.ErrNotFound
		}
		if _, exists := workspace[ref.AgentID]; exists {
			return protocol.ErrExists
		}
		workspace[ref.AgentID] = &record{AgentRecord: checkpoint.AgentRecord{
			Revision: 1, Checkpoint: initial,
		}}
		return nil
	})
}

func (s *Store) Load(ctx context.Context, ref protocol.AgentRef) (checkpoint.AgentRecord, error) {
	data, err := s.load(ctx)
	if err != nil {
		return checkpoint.AgentRecord{}, err
	}
	agent, err := data.agent(ref)
	if err != nil {
		return checkpoint.AgentRecord{}, err
	}
	return agent.AgentRecord, nil
}

func (s *Store) Commit(ctx context.Context, ref protocol.AgentRef, expected protocol.Revision, next checkpoint.Checkpoint, messages []protocol.Message) (protocol.Revision, error) {
	var revision protocol.Revision
	err := s.change(ctx, func(data *database) error {
		agent, err := data.agent(ref)
		if err != nil {
			return err
		}
		if agent.Revision != expected || next.ConsumedThrough < agent.Checkpoint.ConsumedThrough ||
			next.ConsumedThrough > agent.LastSequence ||
			next.HistoryThrough != history.Seq(len(agent.History))+history.Seq(len(messages)) {
			return protocol.ErrConflict
		}
		for _, message := range messages {
			agent.History = append(agent.History, history.Entry{Seq: history.Seq(len(agent.History)) + 1, Message: message})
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

func (s *Store) ListAgents(ctx context.Context) ([]protocol.AgentRef, error) {
	data, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	var refs []protocol.AgentRef
	for workspace, agents := range data.Workspaces {
		for id := range agents {
			refs = append(refs, protocol.AgentRef{WorkspaceID: workspace, AgentID: id})
		}
	}
	return refs, nil
}

func (s *Store) Append(ctx context.Context, ref protocol.AgentRef, event protocol.Event) (protocol.EventSeq, error) {
	encoded, err := json.Marshal(event)
	if err != nil {
		return 0, err
	}
	hash := sha256.Sum256(encoded)
	fingerprint := hex.EncodeToString(hash[:])
	var sequence protocol.EventSeq
	err = s.change(ctx, func(data *database) error {
		agent, err := data.agent(ref)
		if err != nil {
			return err
		}
		if previous, exists := agent.Seen[event.ID]; exists {
			if previous.Fingerprint != fingerprint {
				return protocol.ErrConflict
			}
			sequence = previous.Sequence
			return errUnchanged
		}
		agent.LastSequence++
		sequence = agent.LastSequence
		agent.Pending = append(agent.Pending, protocol.QueuedEvent{Seq: sequence, ReceivedAt: time.Now().UTC(), Event: event})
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

func (s *Store) ReadAfter(ctx context.Context, ref protocol.AgentRef, consumed protocol.EventSeq) ([]protocol.QueuedEvent, error) {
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

func compareSequence(event protocol.QueuedEvent, seq protocol.EventSeq) int {
	if event.Seq < seq {
		return -1
	}
	if event.Seq > seq {
		return 1
	}
	return 0
}

func (data *database) agent(ref protocol.AgentRef) (*record, error) {
	agent := data.Workspaces[ref.WorkspaceID][ref.AgentID]
	if agent == nil {
		return nil, protocol.ErrNotFound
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
	s.status = statusIndex{}
	if err := s.write(data); err != nil {
		return err
	}
	if s.path == "" {
		s.status = buildStatusIndex(nil, data)
		return nil
	}
	// Use the just-persisted data to refresh the polling view. If stat
	// fails, leave it invalid; the next read will check the file again.
	if info, err := os.Stat(s.path); err == nil {
		s.status = buildStatusIndex(info, data)
	}
	return nil
}

func (s *Store) ReadHistory(ctx context.Context, ref protocol.AgentRef, after, through history.Seq) ([]history.Entry, error) {
	data, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	agent, err := data.agent(ref)
	if err != nil {
		return nil, err
	}
	if after > through || through > agent.Checkpoint.HistoryThrough {
		return nil, protocol.ErrInvalid
	}
	return slices.Clone(agent.History[after:through]), nil
}
