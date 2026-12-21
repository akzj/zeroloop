package centerstore

import (
	"context"
	"time"
)

type PeerDelivery interface {
	ClaimPeerMessage(context.Context) (ChatMessage, error)
	FinishPeerMessage(context.Context, PeerResult) (struct{}, error)
}

type PeerResult struct {
	WorkspaceID, AgentID, ID string
	Delivered                bool
}

func (j *JSON) ClaimPeerMessage(ctx context.Context) (ChatMessage, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return ChatMessage{}, err
	}
	var oldest ChatMessage
	key, index := "", 0
	now := j.now()
	for k, messages := range j.state.Messages {
		for i, msg := range messages {
			if msg.PeerState == "claimed" && !now.Before(msg.PeerClaimAt.Add(90*time.Second)) {
				msg.PeerState = "unknown"
				if err := j.writePeerState(k, i, msg); err != nil {
					return ChatMessage{}, err
				}
				return ChatMessage{}, ErrNotFound
			}
			if msg.PeerState != "pending" {
				continue
			}
			if oldest.ID == "" || msg.At.Before(oldest.At) {
				oldest, key, index = msg, k, i
			}
			break
		}
	}
	if oldest.ID == "" {
		return ChatMessage{}, ErrNotFound
	}
	oldest.PeerState, oldest.PeerClaimAt = "claimed", now.UTC()
	return oldest, j.writePeerState(key, index, oldest)
}

func (j *JSON) FinishPeerMessage(ctx context.Context, q PeerResult) (struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	key := agentKey(q.WorkspaceID, q.AgentID)
	for i, msg := range j.state.Messages[key] {
		if msg.ID != q.ID {
			continue
		}
		state := "failed"
		if q.Delivered {
			state = "delivered"
		}
		if msg.PeerState == state {
			return struct{}{}, nil
		}
		if msg.PeerState != "claimed" {
			return struct{}{}, ErrConflict
		}
		msg.PeerState = state
		return struct{}{}, j.writePeerState(key, i, msg)
	}
	return struct{}{}, ErrNotFound
}

func (j *JSON) writePeerState(key string, index int, msg ChatMessage) error {
	next := j.state
	next.Messages = cloneMessages(j.state.Messages)
	messages := append([]ChatMessage(nil), next.Messages[key]...)
	messages[index] = msg
	next.Messages[key] = messages
	return j.publish(next)
}
