package workeragent

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

type testPreviews chan draftFrame

type testPeer struct {
	key      []byte
	previews testPreviews
}

func (p *testPeer) RegisterPreviewKey(_ context.Context, _ centerprotocol.ImageScope, key []byte) error {
	p.key = append([]byte(nil), key...)
	return nil
}

func (p *testPeer) SendPreview(ctx context.Context, b centerprotocol.PreviewBlock) (int, error) {
	v := draftFrame{ChatRef: b.ChatRef, PreviewCursor: b.PreviewCursor, Clear: b.Clear}
	if len(b.Sealed) > 0 {
		block, err := aes.NewCipher(p.key)
		if err != nil {
			return 0, err
		}
		gcm, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return 0, err
		}
		plain, err := gcm.Open(nil, nil, b.Sealed, b.AAD())
		if err != nil {
			return 0, err
		}
		v.Delta = string(plain)
	}
	select {
	case p.previews <- v:
		return v.Offset + len(v.Delta), nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestStreamingConversation(t *testing.T) {
	var calls, replies atomic.Int32
	previews := make(testPreviews, 10)
	peer := &testPeer{previews: previews}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/agent-tools/send_to" {
			replies.Add(1)
			checkTextReply(t, w, r, "你好")
			return
		}
		var q struct{ Stream bool }
		if json.NewDecoder(r.Body).Decode(&q) != nil || !q.Stream || calls.Add(1) != 1 {
			t.Error("expected one streaming request")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		event := func(s string) { fmt.Fprintf(w, "data: %s\r\n\r\n", s); w.(http.Flusher).Flush() }
		event(`{"type":"response.output_item.added","item":{"id":"private","type":"reasoning"}}`)
		event(`{"type":"response.output_text.delta","item_id":"private","delta":"private"}`)
		event(`{"type":"response.output_item.added","output_index":1,"item":{"id":"msg","type":"message","role":"assistant","phase":"final_answer"}}`)
		event(`{"type":"response.function_call_arguments.delta","delta":"args"}`)
		event(`{"type":"response.output_text.delta","item_id":"msg","output_index":1,"delta":"你"}`)
		var attempt string
		for i, want := range []string{"你", "好"} {
			select {
			case p := <-previews:
				if p.WorkspaceID != "ws" || p.AgentID != "agent" || p.Delta != want || p.Offset != i*3 || p.Attempt == "" || attempt != "" && attempt != p.Attempt {
					t.Errorf("preview=%+v", p)
				}
				attempt = p.Attempt
			case <-time.After(time.Second):
				t.Error("no live text")
				return
			}
			if want == "你" {
				event(`{"type":"response.output_text.delta","item_id":"msg","output_index":1,"delta":"好"}`)
			}
		}
		for range 5 {
			io.WriteString(w, ": ping\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
		event(`{"type":"response.completed","response":{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"你好"}]}],"usage":{"input_tokens":50,"output_tokens":2}}}`)
	}))
	defer server.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	sess, err := Open(t.Context(), Config{Provider: "responses", Model: "fixture", BaseURL: server.URL + "/v1", CAFile: ca, IdleTimeout: 850 * time.Millisecond, ToolHTTP: server.Client(), ToolBaseURL: server.URL, ReplyKeys: testReplyKeys{}, Previews: &PreviewChannel{Keys: peer, Sender: peer}})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(t.Context())
	if _, err = sess.testMessage(t.Context(), "ws", "agent", "hello", centerpolicy.Subject{}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || replies.Load() != 1 || len(previews) != 1 || !(<-previews).Clear {
		t.Fatal("expected one inference, one encrypted reply and cleared preview")
	}
}

func TestStreamRequiresCompletion(t *testing.T) {
	for _, raw := range []string{"", "data: [DONE]\n\n", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"} {
		if b, e := readResponseStream(t.Context(), strings.NewReader(raw), nil, nil); e != io.ErrUnexpectedEOF || b != nil {
			t.Fatalf("unexpected %s %v", b, e)
		}
	}
}

type lostPreviewAck struct {
	received int
	sent     int
	probes   int
}

func (s *lostPreviewAck) PublishPreview(_ context.Context, p draftFrame) (int, error) {
	if p.Clear {
		return 0, nil
	}
	s.sent += len(p.Delta)
	if p.Delta == "" {
		s.probes++
	}
	if p.Offset == s.received {
		s.received += len(p.Delta)
	}
	if s.received == 1024 && s.probes == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	return s.received, nil
}

func TestStreamDeltaLostAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		updates := make(chan draftUpdate)
		done := make(chan struct{})
		sink := &lostPreviewAck{}
		go publishStream(t.Context(), sink, centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}, updates, done)
		for n := 1; n <= 100; n++ {
			updates <- draftUpdate{"attempt", strings.Repeat("x", n*1024)}
			time.Sleep(300 * time.Millisecond)
			synctest.Wait()
		}
		close(updates)
		<-done
		if sink.probes != 1 || sink.sent != 100*1024 || sink.received != sink.sent {
			t.Fatalf("unexpected transfer %+v", sink)
		}
	})
}
