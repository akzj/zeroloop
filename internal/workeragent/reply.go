package workeragent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/chatimages"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/protocol"
)

type replyKeyIssuer interface {
	CreateReplyKey(context.Context, centerprotocol.ImageScope) (*keyservice.ImageGrant, error)
}

func (t agentTools) sendReply(ctx context.Context, source string, q toolRequest) (map[string]string, error) {
	if strings.TrimSpace(q.Message) == "" || q.DeliveryID == "" || len(q.DeliveryID) > 512 {
		return nil, errToolInput
	}
	if t.replyKeys == nil {
		return nil, errors.New("encrypted replies unavailable")
	}
	scope := centerprotocol.ImageScope{ChatRef: q.ChatRef, ID: centerprotocol.ReplyID(q.WorkspaceID, q.AgentID, "user", q.DeliveryID)}
	grant, err := t.replyKeys.CreateReplyKey(ctx, scope)
	if err != nil {
		if errors.Is(err, keyservice.ErrUnavailable) {
			return nil, toolHTTPError(503)
		}
		return nil, err
	}
	if grant == nil {
		return nil, errImage
	}
	defer clear(grant.Key)
	// A previous send may have committed even if its HTTP response was lost.
	if grant.Committed {
		return map[string]string{"id": "user", "message_id": scope.ID, "status": "delivered"}, nil
	}
	blob, err := chatimages.SealReply(scope, grant.Ref, grant.Key, q.Message)
	if err != nil {
		return nil, err
	}
	grant.Ref.Digest = centerprotocol.ImageDigest(blob)
	if !grant.Ref.Valid() {
		return nil, errImage
	}
	q.Message = ""
	q.Ref = &grant.Ref
	q.Sealed = blob
	var result map[string]string
	err = t.control.call(ctx, source, centerprotocol.ToolSendTo, q, &result)
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || err == nil && (result["message_id"] != scope.ID || result["status"] != "delivered") {
		return nil, toolHTTPError(503)
	}
	return result, err
}

// conversationModel assigns a delivery phase only to newly generated messages.
// Unmarked entries recovered from older checkpoints must remain private.
type conversationModel struct{ engine.Model }

func (m conversationModel) Generate(ctx context.Context, in engine.ModelInput) (engine.ModelOutput, error) {
	out, err := m.Model.Generate(ctx, in)
	if err != nil {
		return out, err
	}
	textOnly := true
	for _, msg := range out.Messages {
		if msg.Kind != engine.AssistantMessage {
			textOnly = false
		}
	}
	for i := range out.Messages {
		msg := &out.Messages[i]
		if msg.Kind != engine.AssistantMessage {
			continue
		}
		var text string
		if json.Unmarshal(msg.Payload, &text) != nil || strings.TrimSpace(text) == "" {
			return out, protocol.ErrModelProtocol
		}
		// Chat Completions and some Responses providers omit phase. A tool
		// batch must finish and feed back its results before the agent parks.
		if msg.Phase == "" {
			msg.Phase = protocol.Commentary
			if textOnly && i == len(out.Messages)-1 {
				msg.Phase = protocol.FinalAnswer
			}
		}
	}
	return out, nil
}

// Text is a delivery, never a model tool call or a new event in the mailbox.
func (t agentTools) deliverText(ctx context.Context, ref engine.AgentRef, d engine.Delivery) error {
	if d.Message.Phase == "" || t.control == nil {
		return nil
	}
	if d.Message.Phase != protocol.Commentary && d.Message.Phase != protocol.FinalAnswer {
		return protocol.ErrModelProtocol
	}
	var text string
	if err := json.Unmarshal(d.Message.Payload, &text); err != nil {
		return err
	}
	_, err := t.sendReply(ctx, d.SourceEventID, toolRequest{
		ChatRef:   centerprotocol.ChatRef{WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID)},
		Recipient: "user", DeliveryID: d.ID, Message: text,
	})
	if err == nil && d.Message.Phase == protocol.FinalAnswer && strings.HasPrefix(d.SourceEventID, "task:") {
		if len(text) > 8192 {
			text = strings.ToValidUTF8(text[:8100], "") + " [truncated; see child transcript]"
		}
		var receipt map[string]string
		err = t.control.call(ctx, d.SourceEventID, centerprotocol.ToolReport, toolRequest{
			ChatRef:    centerprotocol.ChatRef{WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID)},
			DeliveryID: d.ID, Message: text,
		}, &receipt)
		if err == nil && receipt["status"] != "queued" && receipt["status"] != "inactive" {
			return engine.ErrRetryDelivery
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return engine.ErrRetryDelivery
		}
	}
	if err == nil {
		return nil
	}
	var code toolHTTPError
	var network net.Error
	if errors.As(err, &network) || errors.As(err, &code) && (code >= 500 || code == http.StatusTooManyRequests || code == http.StatusRequestTimeout) {
		return engine.ErrRetryDelivery
	}
	return runFailure{centerprotocol.FailureTool, err}
}
