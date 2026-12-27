package workeragent

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/chatimages"
	"github.com/akzj/zeroloop/internal/keyservice"
)

type replyKeyIssuer interface {
	CreateReplyKey(context.Context, centerprotocol.ImageScope) (*keyservice.ImageGrant, error)
}

func (t agentTools) sendReply(ctx context.Context, source string, q toolRequest) (map[string]string, error) {
	if strings.TrimSpace(q.Message) == "" || len(q.Message) > 8192 || q.DeliveryID == "" || len(q.DeliveryID) > 512 {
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
