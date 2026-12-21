package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
	"github.com/akzj/zeroloop/internal/centerworker"
)

func sendAgentMessage(ctx context.Context, st *centerstoreunix.Client, scope centerstore.JobScope, recipient, text, deliveryID string) (map[string]string, error) {
	if deliveryID == "" || len(deliveryID) > 512 || strings.TrimSpace(text) == "" || len(text) > 8<<10 ||
		!chatID.MatchString(recipient) || (recipient != "user" && recipient == scope.AgentID) {
		return nil, centerstore.ErrInvalid
	}
	key := sha256.Sum256([]byte(scope.WorkspaceID + "\x00" + scope.AgentID + "\x00" + recipient + "\x00" + deliveryID))
	msg := centerstore.ChatMessage{ID: hex.EncodeToString(key[:]), WorkspaceID: scope.WorkspaceID, AgentID: scope.AgentID, Kind: centerstore.ChatAssistant, Text: text}
	status := "delivered"
	if recipient != "user" {
		if scope.PeerDepth >= 8 {
			return nil, centerstore.ErrInvalid
		}
		msg.AgentID, msg.Kind, msg.FromAgent, msg.PeerDepth = recipient, centerstore.ChatUser, scope.AgentID, scope.PeerDepth+1
		status = "queued"
	}
	saved, err := st.AppendMessage(ctx, scope.User, msg)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": recipient, "message_id": saved.ID, "status": status}, nil
}

func relayChat(ctx context.Context, st *centerstoreunix.Client, hub *centerworker.Hub) {
	for ctx.Err() == nil {
		err := relayNext(ctx, st, hub)
		if err == nil {
			continue
		}
		if !errors.Is(err, centerstore.ErrNotFound) && !errors.Is(err, centerworker.ErrNoWorker) && ctx.Err() == nil {
			log.Print("chat delivery will be retried: ", err)
		}
		timer := time.NewTimer(300 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func relayNext(ctx context.Context, st *centerstoreunix.Client, hub *centerworker.Hub) error {
	worker := hub.Worker()
	if worker == "" {
		return centerworker.ErrNoWorker
	}
	msg, err := st.NextInbox(ctx, worker)
	if err != nil {
		return err
	}
	if err := hub.Deliver(ctx, worker, msg); err != nil {
		return err
	}
	_, err = st.AcknowledgeInbox(ctx, centerstore.ChatReceipt{
		ChatRef: centerstore.ChatRef{WorkspaceID: msg.WorkspaceID, AgentID: msg.AgentID}, WorkerID: worker, MessageID: msg.Event.ID,
	})
	return err
}
