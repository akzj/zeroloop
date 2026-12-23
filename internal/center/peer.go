package center

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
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

func relayChat(ctx context.Context, st *centerstoreunix.Client, hub *centerworker.Hub, worker string) {
	request := centerstore.InboxRequest{WorkerID: worker}
	for ctx.Err() == nil {
		batch, err := st.NextInbox(ctx, request)
		if err == nil {
			workspace := batch[0].WorkspaceID
			request.AfterWorkspace = workspace
			var through uint64
			through, err = hub.Deliver(ctx, worker, batch)
			if err == nil {
				// A Worker can disconnect immediately after acknowledging a prefix.
				ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_, err = st.AcknowledgeInbox(ackCtx, centerstore.InboxReceipt{
					WorkerID: worker, WorkspaceID: workspace, Through: through,
				})
				cancel()
			}
		}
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
