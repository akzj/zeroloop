package center

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func sendAgentMessage(ctx context.Context, st *storeclient.Client, scope storeprotocol.JobScope, recipient, text, deliveryID string) (map[string]string, error) {
	if deliveryID == "" || len(deliveryID) > 512 || strings.TrimSpace(text) == "" || len(text) > 8<<10 ||
		!chatID.MatchString(recipient) || (recipient != "user" && recipient == scope.AgentID) {
		return nil, storeprotocol.ErrInvalid
	}
	key := sha256.Sum256([]byte(scope.WorkspaceID + "\x00" + scope.AgentID + "\x00" + recipient + "\x00" + deliveryID))
	msg := storeprotocol.ChatMessage{ID: hex.EncodeToString(key[:]), WorkspaceID: scope.WorkspaceID, AgentID: scope.AgentID, Kind: storeprotocol.ChatAssistant, Text: text}
	status := "delivered"
	if recipient != "user" {
		if scope.PeerDepth >= 8 {
			return nil, storeprotocol.ErrInvalid
		}
		msg.AgentID, msg.Kind, msg.FromAgent, msg.PeerDepth = recipient, storeprotocol.ChatUser, scope.AgentID, scope.PeerDepth+1
		status = "queued"
	}
	saved, err := st.AppendMessage(ctx, scope.User, msg)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": recipient, "message_id": saved.ID, "status": status}, nil
}

func relayChat(ctx context.Context, st *storeclient.Client, hub *centerworker.Hub, worker string, events *eventHub) {
	wake, stop := events.subscribeID(events.workers, worker)
	defer stop()
	request := storeprotocol.InboxRequest{WorkerID: worker}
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
				_, err = st.AcknowledgeInbox(ackCtx, storeprotocol.InboxReceipt{
					WorkerID: worker, WorkspaceID: workspace, Through: through,
				})
				cancel()
				if err == nil {
					slog.Info("inbox.acknowledged", "worker_id", worker, "workspace_id", workspace, "first_event_id", batch[0].Event.ID, "through", through)
				}
			}
		}
		if err == nil {
			continue
		}
		if !errors.Is(err, storeprotocol.ErrNotFound) && !errors.Is(err, centerworker.ErrNoWorker) && ctx.Err() == nil {
			slog.Warn("inbox.retry", "worker_id", worker)
		}
		delay := time.Second
		if errors.Is(err, storeprotocol.ErrNotFound) {
			delay = min(events.interval(), 5*time.Second)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}
