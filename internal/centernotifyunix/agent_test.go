package centernotifyunix

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

func TestAgentStreamFanoutAndReconnect(t *testing.T) {
	s := httptest.NewServer(Handler())
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	client := &Client{http: s.Client(), base: s.URL}
	states := make(chan bool, 8)
	received := make(chan centerprotocol.AgentHint, 8)
	for range 2 {
		go client.WatchAgents(ctx, func(online bool) { states <- online }, func(h centerprotocol.AgentHint) { received <- h })
	}
	expect := func(want bool) {
		t.Helper()
		for range 2 {
			select {
			case online := <-states:
				if online != want {
					t.Fatalf("online=%t", online)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	expect(true)
	input := make(chan centerprotocol.AgentHint, 1)
	go client.PublishAgents(ctx, input)
	send := func() {
		t.Helper()
		h := centerprotocol.AgentHint{Type: centerprotocol.ToolUpdated, WorkspaceID: "ws", AgentID: "agent"}
		input <- h
		for range 2 {
			select {
			case got := <-received:
				if got != h {
					t.Fatalf("got %+v", got)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	send()
	s.CloseClientConnections()
	expect(false)
	expect(true)
	send()
	cancel()
}

func TestAgentHintRejectsPayloadAndAmbiguousScope(t *testing.T) {
	m := Handler()
	for _, body := range []string{
		`{"type":"chat.message.created","workspace_id":"ws","agent_id":"a","text":"private"}`,
		`{"type":"chat.receipt.updated","workspace_id":"ws","agent_id":"a"}`,
		`{"type":"tool.call.updated","workspace_id":"ws"}`,
		`{"type":"unknown","workspace_id":"ws","agent_id":"a"}`,
	} {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest(http.MethodPost, agentPath, strings.NewReader(body)))
		if w.Code != 400 {
			t.Fatalf("got %d for %s", w.Code, body)
		}
	}
}
