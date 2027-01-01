package store

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

// Profiles uses the same lock as workspace creation and reassignment. A worker
// supplies only a reference, never the tenant or the credential identifier.
func (j *JSON) Profiles(ctx context.Context, q sp.ProfileQuery) (out sp.ProfileResult, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err = j.check(ctx); err != nil {
		return out, err
	}
	if q.Worker != "" {
		if q.Save != nil || !validID.MatchString(q.Ref.WorkspaceID) || !validID.MatchString(q.Ref.AgentID) {
			return out, sp.ErrInvalid
		}
		ws, err := j.readWorkspace(q.Ref.WorkspaceID)
		if err != nil {
			return out, err
		}
		if !j.workerOwnsWorkspace(ws, q.Worker) {
			return out, sp.ErrFenced
		}
		a, ok := ws.Agents[q.Ref.AgentID]
		if !ok {
			return out, sp.ErrNotFound
		}
		if a.Lifecycle != sp.ActiveAgent {
			return out, sp.ErrFenced
		}
		if a.ProfileID == "" {
			return out, nil
		}
		p, ok := j.state.LLMProfiles[emailKey(ws.Owner)][a.ProfileID]
		if !ok || p.Model != a.Model || p.ID != a.ProfileID {
			return out, sp.ErrNotFound
		}
		p.LLMProfile = p.LLMProfile.Clone()
		p.Sealed = slices.Clone(p.Sealed)
		out.Selected = &p
		out.Owner = ws.Owner
		return out, nil
	}
	if !validSubject(q.Owner) {
		return out, sp.ErrInvalid
	}
	key := emailKey(q.Owner)
	profiles := j.state.LLMProfiles[key]
	if p := q.Save; p != nil {
		if !validID.MatchString(p.ID) || !p.ValidRoute() || len(p.Sealed) < 29 || len(p.Sealed) > 4096 {
			return out, sp.ErrInvalid
		}
		if old, ok := profiles[p.ID]; ok {
			if !reflect.DeepEqual(old.LLMProfile, p.LLMProfile) {
				return out, sp.ErrConflict
			}
		} else if len(profiles) >= 64 {
			return out, sp.ErrConflict
		}
		next := j.state
		next.LLMProfiles = make(map[string]map[string]sp.StoredProfile)
		maps.Copy(next.LLMProfiles, j.state.LLMProfiles)
		copyProfiles := make(map[string]sp.StoredProfile)
		maps.Copy(copyProfiles, profiles)
		copyProfiles[p.ID] = sp.StoredProfile{LLMProfile: p.LLMProfile.Clone(), Sealed: slices.Clone(p.Sealed)}
		next.LLMProfiles[key] = copyProfiles
		if err = j.publish(next); err != nil {
			return out, err
		}
		profiles = copyProfiles
	}
	out.Profiles = make([]sp.LLMProfile, 0, len(profiles))
	for _, p := range profiles {
		out.Profiles = append(out.Profiles, p.LLMProfile.Clone())
	}
	slices.SortFunc(out.Profiles, func(a, b sp.LLMProfile) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}
