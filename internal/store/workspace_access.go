package store

import (
	"context"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func (j *JSON) WorkspaceAccess(ctx context.Context, id string) (centerprotocol.WorkspaceAccess, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centerprotocol.WorkspaceAccess{}, err
	}
	ws, err := j.readWorkspace(id)
	if err != nil {
		return centerprotocol.WorkspaceAccess{}, err
	}
	return centerprotocol.WorkspaceAccess{Owner: ws.Owner, WorkerID: ws.WorkerID}, nil
}

// HandoffWorkspace fences the old route and checks the checkpoint's mailbox
// cursor before letting a replacement claim work.
func (j *JSON) HandoffWorkspace(ctx context.Context, q centerprotocol.WorkspaceHandoff) (struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return struct{}{}, err
	}
	if q.PreviousWorker == "" || q.Worker == q.PreviousWorker ||
		j.state.Workers[q.PreviousWorker].State != storeprotocol.WorkerRevoked || j.state.Workers[q.Worker].State != storeprotocol.WorkerActive {
		return struct{}{}, storeprotocol.ErrFenced
	}
	if ws.WorkerID == q.Worker && ws.ReceivedThrough >= q.Through {
		return struct{}{}, nil
	}
	if ws.WorkerID != q.PreviousWorker || q.Through < ws.ReceivedThrough || q.Through-ws.ReceivedThrough > uint64(len(ws.Inbox)) {
		return struct{}{}, storeprotocol.ErrConflict
	}
	ws.WorkerID = q.Worker
	if err := j.saveWorkspace(ws); err != nil {
		return struct{}{}, err
	}
	j.emit(inboxAvailable(ws.ID, ws.WorkerID))
	return struct{}{}, nil
}

// ImageAccess resolves both current authority and committed metadata in one read.
func (j *JSON) ImageAccess(ctx context.Context, q centerprotocol.ImageScope) (centerprotocol.ImageAccess, error) {
	var out centerprotocol.ImageAccess
	if !q.Valid() {
		return out, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return out, err
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return out, err
	}
	a, err := ws.agent(q.AgentID)
	if err != nil {
		return out, err
	}
	out.Owner = ws.Owner
	if j.workerOwnsWorkspace(ws, ws.WorkerID) {
		out.Worker = ws.WorkerID
	}
	for _, m := range a.Messages {
		if m.ID != q.ID {
			continue
		}
		out.Exists = true
		if m.FromAgent == "" && m.Images != nil && m.Images.Direction == m.Kind && m.Text == "" && (m.Kind == storeprotocol.ChatAssistant || m.Kind == storeprotocol.ChatUser && m.Author != nil && *m.Author == ws.Owner) {
			out.Ref = *m.Images
			out.Text = m.Text
		}
		break
	}
	return out, nil
}
