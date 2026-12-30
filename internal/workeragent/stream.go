package workeragent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/keyservice"
)

type previewPublisher interface {
	PublishPreview(context.Context, keyservice.ReplyPreview) (int, error)
}

type draftUpdate struct{ attempt, text string }

// Keep the local prefix for recovery, but only send unacknowledged bytes.
// A lost HTTP response triggers an empty probe before retransmission.
func publishStream(ctx context.Context, sink previewPublisher, ref centerprotocol.ChatRef, updates <-chan draftUpdate, done chan<- struct{}) {
	defer close(done)
	var latest draftUpdate
	var cursor keyservice.PreviewCursor
	var probe bool
	var last time.Time
	send := func(delta string, clear bool) (int, error) {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 400*time.Millisecond)
		defer cancel()
		return sink.PublishPreview(c, keyservice.ReplyPreview{ChatRef: ref, PreviewCursor: cursor, Delta: delta, Clear: clear})
	}
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case update, ok := <-updates:
			if !ok {
				if cursor.Attempt != "" {
					_, _ = send("", true)
				}
				return
			}
			latest = update
		case <-tick.C:
			if latest.text == "" {
				continue
			}
			if latest.attempt != cursor.Attempt {
				cursor = keyservice.PreviewCursor{Attempt: latest.attempt}
				probe = false
			}
			delta := latest.text[cursor.Offset:]
			if probe {
				delta = ""
			} else if delta == "" && time.Since(last) < 5*time.Second {
				continue
			}
			n, err := send(delta, false)
			last = time.Now()
			probe = err != nil
			if !probe && n >= 0 && n <= len(latest.text) && (n == len(latest.text) || utf8.RuneStart(latest.text[n])) {
				cursor.Offset = n
			}
		}
	}
}

// Only the terminal response is passed to the SDK, metering and history.
// Partial text is never executable, replayable or treated as a completed turn.
func readResponseStream(ctx context.Context, reader io.Reader, sink previewPublisher, idle *time.Timer) ([]byte, error) {
	a, ok := ctx.Value(attemptKey{}).(attemptInfo)
	var updates chan draftUpdate
	if ok && a.purpose == "inference" && sink != nil {
		updates = make(chan draftUpdate, 1)
		done := make(chan struct{})
		go publishStream(ctx, sink, centerprotocol.ChatRef{WorkspaceID: string(a.ref.WorkspaceID), AgentID: string(a.ref.AgentID)}, updates, done)
		defer func() { close(updates); <-done }()
	}
	// Stop measuring provider inactivity before waiting for preview cleanup.
	if idle != nil {
		defer idle.Stop()
	}
	var draft strings.Builder
	var item, attempt string
	var index int
	scanner := bufio.NewScanner(io.LimitReader(reader, 32<<20))
	scanner.Buffer(make([]byte, 4096), 2*maxProviderBody)
	var data []byte
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) > 0 {
			if rest, found := bytes.CutPrefix(line, []byte("data:")); found {
				if len(data)+len(rest) > 2*maxProviderBody {
					return nil, errors.New("model stream event too large")
				}
				data = append(data, rest...)
				data = append(data, '\n')
			}
			continue
		}
		if len(data) == 0 {
			continue
		}
		if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			return nil, io.ErrUnexpectedEOF
		}
		var event struct {
			Type     string                                 `json:"type"`
			Item     struct{ ID, Role, Type, Phase string } `json:"item"`
			ItemID   string                                 `json:"item_id"`
			Index    int                                    `json:"output_index"`
			Delta    string                                 `json:"delta"`
			Response json.RawMessage                        `json:"response"`
		}
		if json.Unmarshal(data, &event) != nil {
			return nil, errors.New("invalid model stream event")
		}
		data = data[:0]
		switch event.Type {
		case "response.completed", "response.incomplete", "response.failed":
			if len(event.Response) == 0 || len(event.Response) > maxProviderBody {
				return nil, errors.New("invalid terminal response")
			}
			return event.Response, nil
		case "error":
			return nil, errors.New("provider stream failed")
		case "response.output_item.added":
			item = ""
			if event.Item.Type == "message" && event.Item.Role == "assistant" && (event.Item.Phase == "" || event.Item.Phase == "commentary" || event.Item.Phase == "final_answer") {
				item, index = event.Item.ID, event.Index
				draft.Reset()
				attempt = rand.Text()
			}
		case "response.output_item.done":
			if event.Index == index {
				item = ""
			}
		case "response.output_text.delta":
			if item == "" || event.ItemID != item || event.Index != index || updates == nil {
				continue
			}
			if draft.Len()+len(event.Delta) > keyservice.MaxPreviewBytes {
				item = ""
				continue
			}
			draft.WriteString(event.Delta)
			select {
			case <-updates:
			default:
			}
			updates <- draftUpdate{attempt, draft.String()}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return nil, io.ErrUnexpectedEOF
}
