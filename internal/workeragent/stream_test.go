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
	"github.com/akzj/zeroloop/protocol"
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
	for _, profile := range []string{"codex", DeepSeekProfile} {
		t.Run(profile, func(t *testing.T) { testStreamingConversation(t, profile) })
	}
}
func testStreamingConversation(t *testing.T, profile string) {
	var calls, replies atomic.Int32
	states := make(chan protocol.AgentState, 8)
	var session atomic.Pointer[Session]
	checkState := func(want protocol.AgentState) {
		ref := protocol.AgentRef{WorkspaceID: "ws", AgentID: "agent"}
		got := session.Load().Control(t.Context(), ref, "status")
		if got.State != want {
			t.Errorf("snapshot state = %s, want %s", got.State, want)
		}
	}
	previews := make(testPreviews, 10)
	peer := &testPeer{previews: previews}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/agent-tools/send_to" {
			replies.Add(1)
			checkTextReply(t, w, r, "你好")
			return
		}
		checkState(protocol.AgentThinking)
		var q struct{ Stream bool }
		if json.NewDecoder(r.Body).Decode(&q) != nil || !q.Stream || calls.Add(1) != 1 {
			t.Error("expected one streaming request")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		event := func(s string) { fmt.Fprintf(w, "data: %s\r\n\r\n", s); w.(http.Flusher).Flush() }
		if profile == DeepSeekProfile {
			event(`{"type":"message_start","message":{}}`)
			event(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`)
			event(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"private"}}`)
			event(`{"type":"content_block_stop","index":0}`)
			event(`{"type":"content_block_start","index":1,"content_block":{"type":"text"}}`)
			event(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"你"}}`)
		} else {
			event(`{"type":"response.output_item.added","item":{"id":"private","type":"reasoning"}}`)
			event(`{"type":"response.output_text.delta","item_id":"private","delta":"private"}`)
			event(`{"type":"response.output_item.added","output_index":1,"item":{"id":"msg","type":"message","role":"assistant","phase":"final_answer"}}`)
			event(`{"type":"response.function_call_arguments.delta","delta":"args"}`)
			event(`{"type":"response.output_text.delta","item_id":"msg","output_index":1,"delta":"你"}`)
		}
		var attempt string
		for i, want := range []string{"你", "好"} {
			select {
			case p := <-previews:
				if p.WorkspaceID != "ws" || p.AgentID != "agent" || p.Delta != want || p.Offset != i*3 || p.Attempt == "" || attempt != "" && attempt != p.Attempt {
					t.Errorf("preview=%+v", p)
				}
				attempt = p.Attempt
				checkState(protocol.AgentResponding)
			case <-time.After(time.Second):
				t.Error("no live text")
				return
			}
			if want == "你" && profile == DeepSeekProfile {
				event(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"好"}}`)
			} else if want == "你" {
				event(`{"type":"response.output_text.delta","item_id":"msg","output_index":1,"delta":"好"}`)
			}
		}
		for range 5 {
			io.WriteString(w, ": ping\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
		if profile == DeepSeekProfile {
			event(`{"type":"content_block_stop","index":1}`)
			event(`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`)
			event(`{"type":"message_stop"}`)
			return
		}
		event(`{"type":"response.completed","response":{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"你好"}]}],"usage":{"input_tokens":50,"output_tokens":2}}}`)
	}))
	defer server.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	provider := "responses"
	if profile == DeepSeekProfile {
		provider = "messages"
	}
	sess, err := Open(t.Context(), Config{OnStateChange: func(change protocol.AgentStateChange) {
		select {
		case states <- change.State:
		default:
			t.Error("too many state changes")
		}
	}, Profile: profile, Provider: provider, Model: "fixture", BaseURL: server.URL + "/v1", CAFile: ca, IdleTimeout: 850 * time.Millisecond, ToolHTTP: server.Client(), ToolBaseURL: server.URL, ReplyKeys: testReplyKeys{}, Previews: &PreviewChannel{Keys: peer, Sender: peer}})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(t.Context())
	session.Store(sess)
	if _, err = sess.testMessage(t.Context(), "ws", "agent", "hello", centerpolicy.Subject{}); err != nil {
		t.Fatal(err)
	}
	checkState(protocol.AgentWaiting)
	for _, want := range []protocol.AgentState{protocol.AgentThinking, protocol.AgentResponding, protocol.AgentWaiting} {
		select {
		case got := <-states:
			if got != want {
				t.Fatalf("live state = %s, want %s", got, want)
			}
		default:
			t.Fatalf("missing state %s", want)
		}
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

func (p testPreviews) PublishPreview(ctx context.Context, f draftFrame) (int, error) {
	select {
	case p <- f:
		return f.Offset + len(f.Delta), nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestPreviewThirtyHz(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		updates := make(chan draftUpdate)
		done := make(chan struct{})
		frames := make(testPreviews, 64)
		go publishStream(t.Context(), frames, centerprotocol.ChatRef{}, updates, done)
		synctest.Wait()
		// 120 input updates during one second, with no arrivals on tick boundaries.
		for i := 1; i <= 120; i++ {
			updates <- draftUpdate{"a", strings.Repeat("x", i)}
			time.Sleep(time.Second/120 + time.Nanosecond)
			synctest.Wait()
		}
		if len(frames) != 30 {
			t.Fatalf("got %d frames per second", len(frames))
		}
		offset := 0
		for len(frames) > 0 {
			f := <-frames
			if f.Offset != offset || f.Delta == "" {
				t.Fatal(f)
			}
			offset += len(f.Delta)
		}
		if offset != 120 {
			t.Fatal(offset)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if len(frames) != 0 {
			t.Fatal("idle stream sent frames")
		}
		close(updates)
		<-done
	})
}

func TestPreviewLongAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		updates := make(chan draftUpdate)
		done := make(chan struct{})
		frames := make(testPreviews, 2)
		go publishStream(t.Context(), frames, centerprotocol.ChatRef{}, updates, done)
		text := strings.Repeat("你", centerprotocol.MaxPreviewBlocks+2)
		var next string
		for n := 1; n <= centerprotocol.MaxPreviewBlocks+2; n++ {
			updates <- draftUpdate{"a", text[:n*3]}
			time.Sleep(previewInterval)
			synctest.Wait()
			if len(frames) != 1 {
				t.Fatalf("missing frame %d", n)
			}
			f := <-frames
			switch n {
			case centerprotocol.MaxPreviewBlocks + 1:
				next = f.Attempt
				if next == "" || next == "a" || f.Offset != 0 || f.Delta != text[:n*3] {
					t.Fatal("wrong rollover snapshot")
				}
			case centerprotocol.MaxPreviewBlocks + 2:
				if f.Attempt != next || f.Offset != (n-1)*3 || f.Delta != "你" {
					t.Fatal("delta did not resume")
				}
			default:
				if f.Attempt != "a" || f.Offset != (n-1)*3 || f.Delta != "你" {
					t.Fatal(n)
				}
			}
		}
		close(updates)
		<-done
		if f := <-frames; !f.Clear || f.Attempt != next {
			t.Fatal("wrong attempt cleared")
		}
	})
}
