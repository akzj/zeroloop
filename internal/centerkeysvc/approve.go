// Package centerkeysvc is the independent log-unwrap approval boundary.
// Center cannot approve releases; only this service binds a recipient key.
package centerkeysvc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

var (
	ErrDenied      = errors.New("key release denied")
	ErrUnavailable = errors.New("key service unavailable")
)

type Request struct {
	TicketID     string    `json:"ticket_id"`
	JobID        string    `json:"job_id"`
	NodeID       string    `json:"node_id"`
	RecipientPub [32]byte  `json:"recipient_pub"`
	Actor        string    `json:"actor"`
	LogsRef      string    `json:"logs_ref,omitempty"`
	SubmittedAt  time.Time `json:"submitted_at,omitempty"`
}

type Release struct {
	TicketID     string    `json:"ticket_id"`
	WrappedKey   []byte    `json:"wrapped_key"`
	RecipientPub [32]byte  `json:"recipient_pub"`
	ApprovedBy   string    `json:"approved_by"`
	ApprovedAt   time.Time `json:"approved_at"`
	LogsRef      string    `json:"logs_ref,omitempty"`
}

// PendingTicket is the admin-facing queue row. It never includes plaintext logs.
type PendingTicket struct {
	TicketID    string    `json:"ticket_id"`
	JobID       string    `json:"job_id"`
	NodeID      string    `json:"node_id"`
	Actor       string    `json:"actor"`
	LogsRef     string    `json:"logs_ref,omitempty"`
	RecipientFP string    `json:"recipient_fp"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type snapshot struct {
	Version  int                `json:"version"`
	Pending  map[string]Request `json:"pending"`
	Released map[string]Release `json:"released"`
}

type Service struct {
	mu       sync.Mutex
	path     string
	pending  map[string]Request
	released map[string]Release
	wrap     func(Request) ([]byte, error)
	now      func() time.Time
}

func New(wrap func(Request) ([]byte, error)) *Service {
	return &Service{pending: map[string]Request{}, released: map[string]Release{}, wrap: wrap, now: time.Now}
}

// Open loads a durable keysvc snapshot. Empty/missing files start empty.
func Open(path string, wrap func(Request) ([]byte, error)) (*Service, error) {
	if path == "" {
		return nil, ErrDenied
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	s := New(wrap)
	s.path = abs
	data, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var snap snapshot
	if json.Unmarshal(data, &snap) != nil || snap.Version != 1 {
		return nil, errors.New("invalid keysvc snapshot")
	}
	if snap.Pending == nil {
		snap.Pending = map[string]Request{}
	}
	if snap.Released == nil {
		snap.Released = map[string]Release{}
	}
	s.pending, s.released = snap.Pending, snap.Released
	return s, nil
}

func (s *Service) Submit(ctx context.Context, r Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.TicketID == "" || r.JobID == "" || r.NodeID == "" || r.Actor == "" || r.RecipientPub == ([32]byte{}) {
		return ErrDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.pending[r.TicketID]; ok {
		if s.pending[r.TicketID].RecipientPub != r.RecipientPub || s.pending[r.TicketID].LogsRef != r.LogsRef {
			return ErrDenied
		}
		return nil
	}
	if rel, ok := s.released[r.TicketID]; ok {
		if rel.RecipientPub != r.RecipientPub {
			return ErrDenied
		}
		return nil
	}
	if r.SubmittedAt.IsZero() {
		r.SubmittedAt = s.now().UTC()
	} else {
		r.SubmittedAt = r.SubmittedAt.UTC()
	}
	s.pending[r.TicketID] = r
	return s.persistLocked()
}

// Approve is the only path that produces a wrapped key. Center has no equivalent.
func (s *Service) Approve(ctx context.Context, ticketID, approver string) (Release, error) {
	if err := ctx.Err(); err != nil {
		return Release{}, err
	}
	if ticketID == "" || approver == "" || s.wrap == nil {
		return Release{}, ErrDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rel, ok := s.released[ticketID]; ok {
		return cloneRelease(rel), nil
	}
	req, ok := s.pending[ticketID]
	if !ok {
		return Release{}, ErrDenied
	}
	wrapped, err := s.wrap(req)
	if err != nil {
		return Release{}, ErrUnavailable
	}
	rel := Release{
		TicketID: ticketID, WrappedKey: append([]byte(nil), wrapped...),
		RecipientPub: req.RecipientPub, ApprovedBy: approver,
		ApprovedAt: s.now().UTC(), LogsRef: req.LogsRef,
	}
	s.released[ticketID] = rel
	delete(s.pending, ticketID)
	if err := s.persistLocked(); err != nil {
		return Release{}, ErrUnavailable
	}
	return cloneRelease(rel), nil
}

// RetryRelease returns the original wrap only. Changing the recipient fails.
func (s *Service) RetryRelease(ctx context.Context, ticketID string, recipient [32]byte) (Release, error) {
	if err := ctx.Err(); err != nil {
		return Release{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rel, ok := s.released[ticketID]
	if !ok {
		return Release{}, ErrDenied
	}
	if rel.RecipientPub != recipient {
		return Release{}, ErrDenied
	}
	return cloneRelease(rel), nil
}

// Pending returns waiting tickets newest-first for the admin queue.
func (s *Service) Pending(ctx context.Context) ([]PendingTicket, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PendingTicket, 0, len(s.pending))
	for _, r := range s.pending {
		fp := Fingerprint(r.RecipientPub)
		out = append(out, PendingTicket{
			TicketID: r.TicketID, JobID: r.JobID, NodeID: r.NodeID, Actor: r.Actor,
			LogsRef: r.LogsRef, RecipientFP: hex.EncodeToString(fp[:]),
			SubmittedAt: r.SubmittedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SubmittedAt.Equal(out[j].SubmittedAt) {
			return out[i].TicketID > out[j].TicketID
		}
		return out[i].SubmittedAt.After(out[j].SubmittedAt)
	})
	return out, nil
}

func (s *Service) persistLocked() error {
	if s.path == "" {
		return nil
	}
	snap := snapshot{Version: 1, Pending: cloneRequests(s.pending), Released: cloneReleases(s.released)}
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".keysvc-*")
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
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	return nil
}

func cloneRelease(r Release) Release {
	return Release{
		TicketID: r.TicketID, WrappedKey: append([]byte(nil), r.WrappedKey...),
		RecipientPub: r.RecipientPub, ApprovedBy: r.ApprovedBy, ApprovedAt: r.ApprovedAt, LogsRef: r.LogsRef,
	}
}

func cloneRequests(in map[string]Request) map[string]Request {
	out := make(map[string]Request, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneReleases(in map[string]Release) map[string]Release {
	out := make(map[string]Release, len(in))
	for k, v := range in {
		out[k] = cloneRelease(v)
	}
	return out
}

func Fingerprint(pub [32]byte) [32]byte { return sha256.Sum256(pub[:]) }
