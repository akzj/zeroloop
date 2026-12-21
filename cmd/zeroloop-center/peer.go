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

func sendAgentMessage(ctx context.Context, st *centerstoreunix.Client, hub *centerworker.Hub, scope centerstore.JobScope, recipient, text, deliveryID string) (map[string]string, error) {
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
	if recipient == "user" {
		hub.MarkDelivered(scope.TurnID)
	}
	return map[string]string{"id": recipient, "message_id": saved.ID, "status": status}, nil
}

func relayPeerMessages(ctx context.Context, st *centerstoreunix.Client, hub *centerworker.Hub) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !hub.Ready() {
			continue
		}
		msg, err := st.ClaimPeerMessage(ctx)
		if err != nil {
			if !errors.Is(err, centerstore.ErrNotFound) && ctx.Err() == nil {
				log.Print("peer delivery claim failed")
			}
			continue
		}
		turnCtx, cancel := context.WithTimeout(ctx, 65*time.Second)
		err = hub.Reply(turnCtx, *msg.Author, msg)
		cancel()
		if _, finishErr := st.FinishPeerMessage(ctx, centerstore.PeerResult{
			WorkspaceID: msg.WorkspaceID, AgentID: msg.AgentID, ID: msg.ID, Delivered: err == nil,
		}); finishErr != nil && ctx.Err() == nil {
			log.Print("peer delivery result could not be recorded")
		}
	}
}
