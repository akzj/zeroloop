package keyservice

import (
	"context"
	"github.com/akzj/zeroloop/internal/centeridentity"
)

type ReleaseStatus string

const (
	ReleaseStatusPending  ReleaseStatus = "pending"
	ReleaseStatusRejected ReleaseStatus = "rejected"
	ReleaseStatusReleased ReleaseStatus = "released"
	ReleaseStatusExpired  ReleaseStatus = "expired"
)

// GetReleaseStatus reports only the requesting executor's ticket state.
// Expiry supersedes the decision. Collect independently checks eligibility.
func (s *Service) GetReleaseStatus(ctx context.Context, executor, id string) (ReleaseStatus, error) {
	s.mu.Lock()
	row, ok := s.state.Tickets[id]
	s.mu.Unlock()
	if !ok || executor == "" || row.Job.Executor != executor || !s.nodeEnabled(ctx, centeridentity.Executor, executor) {
		return "", ErrDenied
	}
	if !s.now().Before(row.ExpiresAt) {
		return ReleaseStatusExpired, nil
	}
	return ReleaseStatus(row.Status), nil
}

func (c *Client) GetReleaseStatus(ctx context.Context, ticket string) (ReleaseStatus, error) {
	return c.GetReleaseStatusFor(ctx, "", ticket)
}

// GetReleaseStatusFor lets the authority query on behalf of a node.
func (c *Client) GetReleaseStatusFor(ctx context.Context, node, ticket string) (ReleaseStatus, error) {
	r, err := c.call(ctx, "get-release-status", apiRequest{Node: node, TicketID: ticket})
	return r.ReleaseStatus, err
}
