package workeragent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/chatimages"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

var errImage = errors.New("image unavailable or invalid")

type imageKeyReader interface {
	OpenImageKey(context.Context, centerpolicy.Subject, centerprotocol.ImageScope) (*keyservice.ImageGrant, error)
}
type ImageReader struct {
	keys imageKeyReader
	http *http.Client
	url  string
}

func NewImageReader(keys imageKeyReader, c *http.Client, base string) (*ImageReader, error) {
	if keys == nil || c == nil || !strings.HasPrefix(base, "https://") {
		return nil, errImage
	}
	client := *c
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &ImageReader{keys, &client, strings.TrimRight(base, "/") + "/v1/image-read"}, nil
}

func (r *ImageReader) load(ctx context.Context, ref protocol.AgentRef, msg centerprotocol.ImageMessage) (*chatimages.Content, error) {
	if r == nil || !msg.Images.Valid() || msg.Images.Direction != centerprotocol.ChatUser || !idPattern.MatchString(msg.ID) {
		return nil, errImage
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"workspace_id": ref.WorkspaceID, "agent_id": ref.AgentID, "id": msg.ID, "images": msg.Images})
	req, err := http.NewRequestWithContext(ctx, "POST", r.url, bytes.NewReader(raw))
	if err != nil {
		return nil, errImage
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, errImage
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errImage
	}
	blob, err := io.ReadAll(io.LimitReader(resp.Body, centerprotocol.MaxImageBundle+1))
	if err != nil {
		return nil, errImage
	}
	scope := centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID)}, ID: msg.ID}
	grant, err := r.keys.OpenImageKey(ctx, centerpolicy.Subject{}, scope)
	if err != nil || grant == nil {
		return nil, errImage
	}
	defer clear(grant.Key)
	if grant.Ref != msg.Images || grant.Text != msg.Text {
		return nil, errImage
	}
	return chatimages.Open(scope, grant.Ref, msg.Text, grant.Key, blob)
}

// The persisted history and compactor see references only. Hydrate a private
// copy of the provider's requested history, never the durable entries.
type imageHistory struct {
	modelcontext.History
	reader  *ImageReader
	ref     protocol.AgentRef
	through history.Seq
}

func (h imageHistory) ReadAfter(ctx context.Context, after history.Seq) ([]history.Entry, error) {
	entries, err := h.History.ReadAfter(ctx, after)
	if err != nil {
		return nil, err
	}
	entries = append([]history.Entry(nil), entries...)
	remaining := 24 << 20
	for i := len(entries) - 1; i >= 0; i-- {
		e := &entries[i]
		if e.Kind != protocol.UserMessage || len(e.Payload) == 0 || e.Payload[0] != '{' {
			continue
		}
		var msg centerprotocol.ImageMessage
		if json.Unmarshal(e.Payload, &msg) != nil || !msg.Images.Valid() || msg.Images.Direction != centerprotocol.ChatUser || e.EventID != "chat:"+msg.ID {
			return nil, errImage
		}
		var content *chatimages.Content
		if remaining > 0 {
			ref := h.ref
			if e.SourceAgent != "" {
				ref.AgentID = e.SourceAgent
			}
			content, err = h.reader.load(ctx, ref, msg)
		} else {
			err = errImage
		}
		if err == nil {
			remaining -= len(content.Text)
			for _, url := range content.URLs {
				remaining -= len(url)
			}
		}
		if err != nil || remaining < 0 {
			if e.Seq > h.through {
				return nil, errImage
			}
			e.Payload, _ = json.Marshal(msg.Text + " [prior encrypted message unavailable; do not infer their contents]")
			continue
		}
		if len(content.URLs) == 0 {
			e.Payload, _ = json.Marshal(content.Text)
		} else {
			e.Payload, _ = json.Marshal(map[string]any{"text": content.Text, "input_images": content.URLs})
		}
	}
	return entries, nil
}
