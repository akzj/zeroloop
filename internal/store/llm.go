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
	if (q.Delete != "" && q.Edit != nil) || ((q.Delete != "" || q.Edit != nil) && (q.Worker != "" || q.Save != nil)) {
		return out, sp.ErrInvalid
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
		out.BindingVersion = a.BindingVersion
		out.Selected = &p
		out.Agent = &a.Agent
		if parent, ok := ws.Agents[a.ParentID]; ok {
			out.CanMessageParent = parent.Lifecycle == sp.ActiveAgent && canAssign(parent, a)
		}
		out.Owner = ws.Owner
		return out, nil
	}
	if !validSubject(q.Owner) {
		return out, sp.ErrInvalid
	}
	key := emailKey(q.Owner)
	profiles := j.state.LLMProfiles[key]
	if q.Edit != nil {
		return j.editAgentLocked(q, profiles)
	}
	if q.Delete != "" {
		if !validID.MatchString(q.Delete) {
			return out, sp.ErrInvalid
		}
		if _, ok := profiles[q.Delete]; !ok {
			return out, sp.ErrNotFound
		}
		// Include branches and archived agents. Never orphan a binding, even
		// when creation or reassignment races a delete from another tab.
		err = j.walkWorkspacesLocked(ctx, q.Owner, func(ws workspaceChat) {
			for _, a := range ws.Agents {
				if (a.ProfileID == q.Delete || a.ChildProfile == q.Delete) && out.InUse == nil {
					out.InUse = &sp.ChatRef{WorkspaceID: ws.ID, AgentID: a.ID}
				}
			}
		})
		if err != nil || out.InUse != nil {
			return out, err
		}
		next := j.state
		next.LLMProfiles = maps.Clone(j.state.LLMProfiles)
		profiles = maps.Clone(profiles)
		delete(profiles, q.Delete)
		if len(profiles) == 0 {
			delete(next.LLMProfiles, key)
		} else {
			next.LLMProfiles[key] = profiles
		}
		if err = j.publish(next); err != nil {
			return out, err
		}
	}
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

func (j *JSON) editAgentLocked(q sp.ProfileQuery, profiles map[string]sp.StoredProfile) (out sp.ProfileResult, err error) {
	edit := q.Edit
	if !validID.MatchString(q.Ref.AgentID) || !validName.MatchString(edit.Name) || !validID.MatchString(edit.Target.ID) {
		return out, sp.ErrInvalid
	}
	ws, err := j.readWorkspace(q.Ref.WorkspaceID)
	if err != nil {
		return out, err
	}
	if ws.Owner != q.Owner {
		return out, sp.ErrNotFound
	}
	a, err := ws.agent(q.Ref.AgentID)
	if err != nil {
		return out, err
	}
	target, ok := profiles[edit.Target.ID]
	if !ok {
		return out, sp.ErrNotFound
	}
	if a.Lifecycle != sp.ActiveAgent || edit.BindingVersion != a.BindingVersion || edit.PreviousName != a.Name || !reflect.DeepEqual(target.LLMProfile, edit.Target) {
		return out, sp.ErrConflict
	}
	if edit.ChildProfile != nil {
		child := *edit.ChildProfile
		if child != "" {
			if _, ok := profiles[child]; !ok || a.ParentID != "" || a.ID == "user" {
				return out, sp.ErrInvalid
			}
		} else if edit.ShareExecutors {
			return out, sp.ErrInvalid
		}
		if a.ChildProfile != child || a.ShareExecutors != edit.ShareExecutors {
			a.ChildProfile, a.ShareExecutors = child, edit.ShareExecutors
			if a.ProfileID == target.ID {
				a.BindingVersion++
			}
		}
	}
	if a.ProfileID != target.ID {
		a.ProfileID, a.Model = target.ID, target.Model
		a.BindingVersion++
	}
	a.Name = edit.Name
	ws.Agents[a.ID] = a
	if err = j.saveWorkspace(ws); err != nil {
		return out, err
	}
	out.Agent = &a.Agent
	return out, nil
}
