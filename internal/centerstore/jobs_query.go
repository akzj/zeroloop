package centerstore

import (
	"context"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

// ListJobsForUser returns a copy of jobs whose Spec.Authorization.User matches,
// sorted by job ID.
func (j *JSON) ListJobsForUser(ctx context.Context, user centerpolicy.Subject) ([]Job, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	out := make([]Job, 0)
	for _, job := range j.state.Jobs {
		if job.Spec.Authorization.User == user {
			out = append(out, job)
		}
	}
	slices.SortFunc(out, func(a, b Job) int { return strings.Compare(a.Spec.ID, b.Spec.ID) })
	return out, nil
}
