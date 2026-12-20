package apphost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/akzj/zeroloop"
)

type WorkspaceCard struct {
	ID         zeroloop.WorkspaceID `json:"id"`
	AgentCount int                  `json:"agent_count"`
}

func (a *App) defaultWorkspace() zeroloop.WorkspaceID {
	if a.Workspace != "" {
		return a.Workspace
	}
	return DefaultWorkspace
}

func (a *App) ActiveWorkspace() zeroloop.WorkspaceID {
	ref := a.Active()
	if ref.WorkspaceID != "" {
		return ref.WorkspaceID
	}
	return a.defaultWorkspace()
}

func (a *App) workspaceMetaLocked(id zeroloop.WorkspaceID) WorkspaceMeta {
	if id == a.defaultWorkspace() {
		return WorkspaceMeta{ActiveAgent: a.Meta.ActiveAgent, Agents: a.Meta.Agents}
	}
	return a.Meta.Workspaces[string(id)]
}

func (a *App) setWorkspaceMetaLocked(id zeroloop.WorkspaceID, group WorkspaceMeta) {
	if id == a.defaultWorkspace() {
		a.Meta.Agents, a.Meta.ActiveAgent = group.Agents, group.ActiveAgent
		return
	}
	if a.Meta.Workspaces == nil {
		a.Meta.Workspaces = make(map[string]WorkspaceMeta)
	}
	a.Meta.Workspaces[string(id)] = group
}

func (a *App) hasWorkspaceLocked(id zeroloop.WorkspaceID) bool {
	_, exists := a.Meta.Workspaces[string(id)]
	return id == a.defaultWorkspace() || exists
}

func (a *App) WorkspaceCards() []WorkspaceCard {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.workspaceCardsLocked()
}

func (a *App) workspaceCardsLocked() []WorkspaceCard {
	cards := []WorkspaceCard{{ID: a.defaultWorkspace(), AgentCount: len(a.Meta.Agents)}}
	for id, group := range a.Meta.Workspaces {
		if zeroloop.WorkspaceID(id) != a.defaultWorkspace() {
			cards = append(cards, WorkspaceCard{ID: zeroloop.WorkspaceID(id), AgentCount: len(group.Agents)})
		}
	}
	slices.SortFunc(cards[1:], func(a, b WorkspaceCard) int { return cmp.Compare(a.ID, b.ID) })
	return cards
}

func (a *App) selectionWorkspace(expected zeroloop.WorkspaceID) (zeroloop.WorkspaceID, error) {
	current := a.ActiveWorkspace()
	if expected != "" && expected != current {
		return "", fmt.Errorf("active workspace changed; select it again")
	}
	return current, nil
}

func (a *App) resolvePeer(workspace zeroloop.WorkspaceID, id string) (zeroloop.AgentRef, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.workspaceMetaLocked(workspace).Agents[id]
	return zeroloop.AgentRef{WorkspaceID: workspace, AgentID: zeroloop.AgentID(id)}, ok
}

func (a *App) selectWorkspace(ctx context.Context, id zeroloop.WorkspaceID) error {
	a.mu.Lock()
	if !a.hasWorkspaceLocked(id) {
		a.mu.Unlock()
		return fmt.Errorf("unknown workspace %q", id)
	}
	group := a.workspaceMetaLocked(id)
	active := group.ActiveAgent
	if _, ok := group.Agents[active]; !ok {
		active = ""
		for candidate := range group.Agents {
			if active == "" || candidate < active {
				active = candidate
			}
		}
		if _, ok := group.Agents[DefaultAgentID]; ok {
			active = DefaultAgentID
		}
	}
	ref := zeroloop.AgentRef{WorkspaceID: id, AgentID: zeroloop.AgentID(active)}
	if active == "" {
		a.setSelectionLocked(ref)
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	return a.selectAgent(ctx, ref)
}

func (a *App) SwitchWorkspace(ctx context.Context, id zeroloop.WorkspaceID) error {
	a.selectionMu.Lock()
	defer a.selectionMu.Unlock()
	if err := a.selectWorkspace(ctx, id); err != nil {
		return err
	}
	return a.SaveMeta()
}

func (a *App) NewWorkspace(ctx context.Context, id zeroloop.WorkspaceID) error {
	if err := ValidateAgentID(string(id)); err != nil {
		return fmt.Errorf("workspace id must match %s", agentIDPattern.String())
	}
	a.selectionMu.Lock()
	defer a.selectionMu.Unlock()
	a.mu.Lock()
	exists := a.hasWorkspaceLocked(id)
	a.mu.Unlock()
	if exists {
		return fmt.Errorf("workspace %q already exists", id)
	}
	if err := a.Engine.CreateWorkspace(ctx, id); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	a.mu.Lock()
	a.setSelectionLocked(zeroloop.AgentRef{WorkspaceID: id})
	a.mu.Unlock()
	return a.SaveMeta()
}
