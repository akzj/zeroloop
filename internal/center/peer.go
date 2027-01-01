package center

import (
	"context"
	"github.com/akzj/zeroloop/internal/centerprotocol"

	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func sendAgentMessage(ctx context.Context, st *storeclient.Client, scope storeprotocol.JobScope, recipient, text, deliveryID string, ref *centerprotocol.ImageRef, blob []byte) (map[string]string, error) {
	if deliveryID == "" || len(deliveryID) > 512 || !chatID.MatchString(recipient) || recipient == scope.AgentID && recipient != "user" {
		return nil, storeprotocol.ErrInvalid
	}
	msg := storeprotocol.ChatMessage{ID: centerprotocol.ReplyID(scope.WorkspaceID, scope.AgentID, recipient, deliveryID), WorkspaceID: scope.WorkspaceID, AgentID: scope.AgentID, Kind: storeprotocol.ChatAssistant}
	status := "delivered"
	if recipient == "user" {
		if text != "" || ref == nil || !ref.Valid() || ref.Direction != centerprotocol.ChatAssistant || len(blob) <= 28 || len(blob) > centerprotocol.MaxImageBundle || ref.Digest != centerprotocol.ImageDigest(blob) {
			return nil, storeprotocol.ErrInvalid
		}
		if _, err := archiveImage(imageDir(), blob); err != nil {
			return nil, err
		}
		msg.Images = ref
	} else {
		if ref != nil || len(blob) != 0 || scope.PeerDepth >= 8 || strings.TrimSpace(text) == "" || len(text) > 8<<10 {
			return nil, storeprotocol.ErrInvalid
		}
		msg.AgentID, msg.Kind, msg.FromAgent, msg.PeerDepth, msg.Text = recipient, storeprotocol.ChatUser, scope.AgentID, scope.PeerDepth+1, text
		status = "queued"
	}
	saved, err := st.AppendMessage(ctx, scope.User, msg)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": recipient, "message_id": saved.ID, "status": status}, nil
}

func relayChat(ctx context.Context, st *storeclient.Client, hub *centerworker.Hub, worker string, events *eventHub, broker *agentStateBroker) {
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
				var target string
				if batch[0].Lifecycle != "" {
					target = batch[0].AgentID
				}
				_, err = st.AcknowledgeInbox(ackCtx, storeprotocol.InboxReceipt{
					LifecycleAgent: target, WorkerID: worker, WorkspaceID: workspace, Through: through,
				})
				if err == nil && target != "" {
					if user, e := st.ResolveAgentOwner(ackCtx, batch[0].ChatRef, worker); e == nil {
						broker.catalog(user, workspace)
					}
				}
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
