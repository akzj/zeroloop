// Package centerkeysvc is the independent log-unwrap approval boundary.
// Center cannot approve releases; only this service binds a recipient key.
package centerkeysvc

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"time"
)

var (
	ErrDenied      = errors.New("key release denied")
	ErrUnavailable = errors.New("key service unavailable")
)

type Request struct {
	TicketID     string
	JobID        string
	NodeID       string
	RecipientPub [32]byte
	Actor        string
}

type Release struct {
	TicketID     string
	WrappedKey   []byte
	RecipientPub [32]byte
	ApprovedBy   string
	ApprovedAt   time.Time
}

type Service struct {
	mu       sync.Mutex
	pending  map[string]Request
	released map[string]Release
	wrap     func(Request) ([]byte, error)
	now      func() time.Time
}

func New(wrap func(Request) ([]byte, error)) *Service {
	return &Service{pending: map[string]Request{}, released: map[string]Release{}, wrap: wrap, now: time.Now}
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
		if s.pending[r.TicketID].RecipientPub != r.RecipientPub {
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
	s.pending[r.TicketID] = r
	return nil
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
		return rel, nil
	}
	req, ok := s.pending[ticketID]
	if !ok {
		return Release{}, ErrDenied
	}
	wrapped, err := s.wrap(req)
	if err != nil {
		return Release{}, ErrUnavailable
	}
	rel := Release{TicketID: ticketID, WrappedKey: wrapped, RecipientPub: req.RecipientPub, ApprovedBy: approver, ApprovedAt: s.now().UTC()}
	s.released[ticketID] = rel
	delete(s.pending, ticketID)
	return rel, nil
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
	return rel, nil
}

func Fingerprint(pub [32]byte) [32]byte { return sha256.Sum256(pub[:]) }
