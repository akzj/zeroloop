// Package centeralert stores append-only IP policy events for the admin UI.
// Alert and suspend never revoke node identity through this path.
package centeralert

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

var (
	ErrInvalid = errors.New("invalid alert event")
)

const maxEvents = 5000

// Event is a recorded IP policy decision. Plaintext secrets never appear here.
type Event struct {
	Sequence uint64                `json:"sequence"`
	At       time.Time             `json:"at"`
	Address  string                `json:"address"`
	Action   centerpolicy.IPAction `json:"action"`
	Path     string                `json:"path,omitempty"`
	NodeID   string                `json:"node_id,omitempty"`
}

type snapshot struct {
	Version int     `json:"version"`
	Events  []Event `json:"events"`
}

// Log is a durable append-only alert journal for the development host.
type Log struct {
	mu     sync.Mutex
	path   string
	events []Event
	now    func() time.Time
}

func Open(path string) (*Log, error) {
	if path == "" {
		return nil, ErrInvalid
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	l := &Log{path: abs, now: time.Now}
	data, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	var snap snapshot
	if json.Unmarshal(data, &snap) != nil || snap.Version != 1 {
		return nil, errors.New("invalid alert snapshot")
	}
	for i, e := range snap.Events {
		if e.Sequence != uint64(i+1) || e.At.IsZero() || e.Address == "" || e.Action == "" {
			return nil, errors.New("invalid alert snapshot")
		}
	}
	l.events = snap.Events
	return l, nil
}

func (l *Log) Append(ctx context.Context, address string, action centerpolicy.IPAction, path, nodeID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if address == "" || action == "" {
		return ErrInvalid
	}
	switch action {
	case centerpolicy.IPAlert, centerpolicy.IPReject, centerpolicy.IPSuspend:
	default:
		return ErrInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	next := append([]Event(nil), l.events...)
	next = append(next, Event{
		Sequence: uint64(len(next) + 1),
		At:       l.now().UTC(),
		Address:  address,
		Action:   action,
		Path:     path,
		NodeID:   nodeID,
	})
	if len(next) > maxEvents {
		trim := len(next) - maxEvents
		next = append([]Event(nil), next[trim:]...)
		for i := range next {
			next[i].Sequence = uint64(i + 1)
		}
	}
	if err := l.persist(next); err != nil {
		return err
	}
	l.events = next
	return nil
}

// Recent returns the newest events first, up to limit (1–200).
func (l *Log) Recent(ctx context.Context, limit int) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 200 {
		return nil, ErrInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.events)
	if n == 0 {
		return nil, nil
	}
	if limit > n {
		limit = n
	}
	out := make([]Event, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, l.events[i])
	}
	return out, nil
}

func (l *Log) persist(events []Event) error {
	raw, err := json.Marshal(snapshot{Version: 1, Events: events})
	if err != nil {
		return err
	}
	dir := filepath.Dir(l.path)
	tmp, err := os.CreateTemp(dir, ".alerts-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, l.path)
}
