package store

import (
	"cmp"
	"context"
	"github.com/akzj/zeroloop/internal/event"
	"slices"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

const (
	maxPolicyEntries = 10000
	policyPageSize   = 50
)

type Policy struct {
	Revision    uint64                             `json:"revision"`
	Grants      []storeprotocol.Grant              `json:"grants"`
	Delegations []storeprotocol.ExecutorDelegation `json:"delegations"`
}

var _ centerpolicy.Authority = (*JSON)(nil)

func (j *JSON) ChangeExecutorProfile(ctx context.Context, q storeprotocol.ExecutorProfileUpdate) (uint64, error) {
	q.Environment = strings.TrimSpace(q.Environment)
	q.Purpose = strings.TrimSpace(q.Purpose)
	if !validID.MatchString(q.ExecutorID) || len(q.Environment) > 64 || len(q.Purpose) > 512 || strings.ContainsAny(q.Environment+q.Purpose, "\n\r\x00") {
		return 0, storeprotocol.ErrInvalid
	}
	return j.changePolicy(ctx, func(next *snapshot) error {
		if next.Executors[q.ExecutorID].State != storeprotocol.Active {
			return storeprotocol.ErrFenced
		}
		if next.ExecutorProfiles[q.ExecutorID].Revision != q.Revision {
			return storeprotocol.ErrConflict
		}
		next.ExecutorProfiles = cloneMap(next.ExecutorProfiles)
		q.Revision = next.Policy.Revision
		next.ExecutorProfiles[q.ExecutorID] = q.ExecutorProfile
		return nil
	})
}

// Only removal of archived direct grants is allowed. No admin action can opt in an Agent.
func (j *JSON) ChangePolicyGrant(ctx context.Context, q storeprotocol.PolicyGrantChange) (uint64, error) {
	if q.Action != storeprotocol.PolicyDelete || !q.Grant.Request.Valid() {
		return 0, storeprotocol.ErrInvalid
	}
	return j.changePolicy(ctx, func(next *snapshot) error {
		i := slices.IndexFunc(next.Policy.Grants, func(g storeprotocol.Grant) bool { return g.Request == q.Grant.Request })
		if i < 0 || next.Policy.Grants[i].Revision != q.Expected {
			return storeprotocol.ErrConflict
		}
		next.Policy.Grants = slices.Delete(slices.Clone(next.Policy.Grants), i, i+1)
		return nil
	})
}

func delegationKey(d storeprotocol.ExecutorDelegation) storeprotocol.ExecutorDelegation {
	d.ID, d.Revision = 0, 0
	d.ExpiresAt = time.Time{}
	return d
}

func (j *JSON) ChangePolicyDelegation(ctx context.Context, q storeprotocol.PolicyDelegationChange) (uint64, error) {
	d := q.Delegation
	if d.Operation != centerpolicy.OperationShell || !validDelegation(d) || q.Action == storeprotocol.PolicyUpdate || (q.Action != storeprotocol.PolicyDelete && d.WorkspaceID != "") {
		return 0, storeprotocol.ErrInvalid
	}
	return j.changePolicy(ctx, func(next *snapshot) error {
		index := slices.IndexFunc(next.Policy.Delegations, func(v storeprotocol.ExecutorDelegation) bool {
			return delegationKey(v) == delegationKey(d)
		})
		current := uint64(0)
		if index >= 0 {
			current = next.Policy.Delegations[index].Revision
		}
		if err := checkPolicyChange(q.Action, q.Expected, current); err != nil {
			return err
		}
		if q.Action == storeprotocol.PolicyDelete {
			next.Policy.Delegations = slices.Delete(slices.Clone(next.Policy.Delegations), index, index+1)
			next.removeDelegatedAccess(j.state.Policy.Delegations[index])
			return nil
		}
		if next.Executors[d.ExecutorID].State != storeprotocol.Active {
			return storeprotocol.ErrFenced
		}
		if !d.ExpiresAt.IsZero() {
			d.ExpiresAt = d.ExpiresAt.UTC()
			if !d.ExpiresAt.After(j.now()) {
				return storeprotocol.ErrInvalid
			}
		}
		d.ID, d.Revision = next.Policy.Revision, next.Policy.Revision
		next.Policy.Delegations = append(slices.Clone(next.Policy.Delegations), d)
		return nil
	})
}

func (s *snapshot) removeDelegatedAccess(d storeprotocol.ExecutorDelegation) {
	if d.WorkspaceID != "" {
		return
	}
	prefix := grantPrefix(d.ID)
	s.AgentAccess = cloneMap(s.AgentAccess)
	s.AccessExpiry = cloneMap(s.AccessExpiry)
	for key := range s.AgentAccess {
		if strings.HasPrefix(key, prefix) {
			delete(s.AgentAccess, key)
			delete(s.AccessExpiry, key)
		}
	}
}

func checkPolicyChange(action storeprotocol.PolicyAction, expected, current uint64) error {
	switch action {
	case storeprotocol.PolicyCreate:
		if expected != 0 {
			return storeprotocol.ErrInvalid
		}
		if current != 0 {
			return storeprotocol.ErrConflict
		}
	case storeprotocol.PolicyUpdate, storeprotocol.PolicyDelete:
		if expected == 0 {
			return storeprotocol.ErrInvalid
		}
		if current != expected {
			return storeprotocol.ErrConflict
		}
	default:
		return storeprotocol.ErrInvalid
	}
	return nil
}

func (j *JSON) changePolicy(ctx context.Context, edit func(*snapshot) error) (uint64, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return 0, err
	}
	next := j.state
	if next.Policy.Revision == ^uint64(0) {
		return 0, storeprotocol.ErrInvalid
	}
	next.Policy.Revision++
	if err := edit(&next); err != nil {
		return 0, err
	}
	if len(next.Policy.Grants)+len(next.Policy.Delegations) > maxPolicyEntries {
		return 0, storeprotocol.ErrInvalid
	}
	var changes []event.Event
	if len(next.Policy.Delegations) < len(j.state.Policy.Delegations) {
		for executor, ids := range j.active {
			for id := range ids {
				job := j.state.Jobs[id]
				auth := job.Spec.Authorization
				if job.State == storeprotocol.Pending && !next.hasUserAccess(auth.User, executor, j.now()) {
					changes = cancelQueued(&next, job, changes)
				}
			}
		}
	}
	if err := j.publish(next, changes...); err != nil {
		return 0, err
	}
	return next.Policy.Revision, nil
}

func (j *JSON) EvaluateExecution(ctx context.Context, r centerpolicy.Request) (centerpolicy.Evaluation, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centerpolicy.Evaluation{}, err
	}
	e := centerpolicy.Evaluation{Request: r, Revision: j.state.Policy.Revision}
	if j.state.Executors[r.ExecutorID].State != storeprotocol.Active {
		return e, nil
	}
	grant := j.agentGrants(r.User, r.WorkspaceID, r.AgentID)[executorOperation{r.ExecutorID, r.Operation}]
	e.UserAllows, e.AgentAllows, e.ExecutorAllows = grant.UserAllows, grant.AgentAllows, grant.ExecutorAllows
	return e, nil
}

func (p Policy) valid() bool {
	if len(p.Grants)+len(p.Delegations) > maxPolicyEntries {
		return false
	}
	ids, versions := make(map[uint64]bool), make(map[uint64]bool)
	validRevision := func(id, rev uint64) bool {
		if id == 0 || id > rev || rev > p.Revision || ids[id] || versions[rev] {
			return false
		}
		ids[id], versions[rev] = true, true
		return true
	}
	seen := make(map[centerpolicy.Request]bool, len(p.Grants))
	for _, g := range p.Grants {
		if !g.Request.Valid() || seen[g.Request] || !validRevision(g.ID, g.Revision) {
			return false
		}
		seen[g.Request] = true
	}
	seenDelegations := make(map[storeprotocol.ExecutorDelegation]bool)
	for _, d := range p.Delegations {
		k := delegationKey(d)
		if !validDelegation(d) || seenDelegations[k] || !validRevision(d.ID, d.Revision) {
			return false
		}
		seenDelegations[k] = true
	}
	return true
}

// Snapshot validation must accept legacy delegations until migration. New writes are Shell-only.
func validDelegation(d storeprotocol.ExecutorDelegation) bool {
	return validSubject(d.User) && (d.WorkspaceID == "" || validID.MatchString(d.WorkspaceID)) && validID.MatchString(d.ExecutorID) &&
		(d.Operation == centerpolicy.OperationShell || d.Operation == "task")
}

func (j *JSON) ExecutionPolicy(ctx context.Context, q storeprotocol.ExecutionPolicyRequest) (storeprotocol.ExecutionPolicy, error) {
	for _, id := range []string{q.WorkspaceID, q.AgentID, q.ExecutorID} {
		if id != "" && !validID.MatchString(id) {
			return storeprotocol.ExecutionPolicy{}, storeprotocol.ErrInvalid
		}
	}
	if q.User != nil && !validSubject(*q.User) {
		return storeprotocol.ExecutionPolicy{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.ExecutionPolicy{}, err
	}
	p := j.state.Policy
	matches := func(id uint64, user centerpolicy.Subject, ws, agent, executor string) bool {
		return id > q.After && (q.User == nil || *q.User == user) &&
			(q.WorkspaceID == "" || q.WorkspaceID == ws) && (q.AgentID == "" || q.AgentID == agent) &&
			(q.ExecutorID == "" || q.ExecutorID == executor)
	}
	type entry struct {
		id         uint64
		delegation bool
		index      int
	}
	entries := make([]entry, 0)
	for i, g := range p.Grants {
		r := g.Request
		if matches(g.ID, r.User, r.WorkspaceID, r.AgentID, r.ExecutorID) {
			entries = append(entries, entry{id: g.ID, index: i})
		}
	}
	for i, d := range p.Delegations {
		if matches(d.ID, d.User, d.WorkspaceID, "", d.ExecutorID) {
			entries = append(entries, entry{id: d.ID, delegation: true, index: i})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int { return cmp.Compare(a.id, b.id) })
	page := storeprotocol.ExecutionPolicy{Revision: p.Revision, Grants: []storeprotocol.Grant{}, Delegations: []storeprotocol.ExecutorDelegation{}}
	if len(entries) > policyPageSize {
		entries = entries[:policyPageSize]
		page.Next = entries[len(entries)-1].id
	}
	for _, e := range entries {
		if e.delegation {
			page.Delegations = append(page.Delegations, p.Delegations[e.index])
		} else {
			page.Grants = append(page.Grants, p.Grants[e.index])
		}
	}
	seen := make(map[centerpolicy.Subject]bool)
	addEmail := func(user centerpolicy.Subject) {
		if email := j.state.UserEmails[emailKey(user)]; email != "" && !seen[user] {
			page.UserEmails = append(page.UserEmails, storeprotocol.UserEmail{User: user, Email: email})
			seen[user] = true
		}
	}
	page.Profiles = make(map[string]storeprotocol.ExecutorProfile)
	for _, g := range page.Grants {
		addEmail(g.Request.User)
		id := g.Request.ExecutorID
		page.Profiles[id] = j.state.ExecutorProfiles[id]
	}
	for _, d := range page.Delegations {
		addEmail(d.User)
		page.Profiles[d.ExecutorID] = j.state.ExecutorProfiles[d.ExecutorID]
	}
	return page, nil
}

func (j *JSON) ExecutorDirectory(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.ExecutorDirectoryPage, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	page := storeprotocol.ExecutorDirectoryPage{Items: []storeprotocol.ExecutorDirectoryEntry{}}
	if err := j.check(ctx); err != nil {
		return page, err
	}
	if q.Key != "" && !validID.MatchString(q.Key) {
		return page, storeprotocol.ErrInvalid
	}
	var ids []string
	for id, node := range j.state.Executors {
		if id > q.Key && node.State == storeprotocol.Active {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) > policyPageSize {
		ids = ids[:policyPageSize]
		page.Next = ids[len(ids)-1]
	}
	for _, id := range ids {
		s := j.state.Sessions[id]
		page.Items = append(page.Items, storeprotocol.ExecutorDirectoryEntry{ID: id, Name: j.state.Executors[id].Name, Online: s.Epoch != 0 && !s.Closed})
	}
	return page, nil
}
