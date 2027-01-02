package center

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/protocol"
)

// Only Center-authored text may appear in a System message.
func failureMessage(code string) string {
	switch code {
	case "model_recovering":
		return "Model temporarily unavailable. Work is saved and the Agent will retry automatically."
	case "model_recovered":
		return "Model connection restored. The Agent resumed work."
	case centerprotocol.FailureModelTimeout:
		return "The model request timed out. Send a message to resume."
	case centerprotocol.FailureModelRate:
		return "The model provider is rate limiting requests. Please try again later."
	case centerprotocol.FailureModelUnavailable:
		return "The model service is unavailable. Please try again later."
	case centerprotocol.FailureModelNetwork:
		return "Worker network policy blocked the model endpoint. Check the Base URL or ask your administrator to allow it. Automatic retries stopped."
	case centerprotocol.FailureModelRejected:
		return "The model provider rejected the request. Check the model configuration and input."
	case centerprotocol.FailureModelInput:
		return "The Agent could not prepare the model input."
	case centerprotocol.FailureModelOutput:
		return "The Agent could not use the model response."
	case centerprotocol.FailureTool:
		return "The Agent could not record a tool result. Check the task status before repeating it."
	default:
		return "The Agent encountered a system error while processing this conversation."
	}
}

func receiveAgentFailure(identity *centeridentity.Authenticator, store *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		worker, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil {
			http.Error(w, "node not admitted", http.StatusForbidden)
			return
		}
		var report centerprotocol.AgentRunFailure
		if err := servicehttp.Decode(r.Body, 1024, &report); err != nil ||
			len(report.NoticeID) > 64 || !chatID.MatchString(report.NoticeID) {
			http.Error(w, "invalid failure notice", http.StatusBadRequest)
			return
		}
		owner, err := store.ResolveAgentOwner(r.Context(), report.ChatRef, worker.Node().ID)
		if err != nil {
			writeAgentToolError(w, err)
			return
		}
		_, err = store.AppendMessage(r.Context(), owner, storeprotocol.ChatMessage{
			ID: "system-" + report.NoticeID, WorkspaceID: report.WorkspaceID, AgentID: report.AgentID,
			Kind: storeprotocol.ChatSystem, Text: failureMessage(report.Code),
		})
		if err != nil {
			writeAgentToolError(w, err)
			return
		}
		if report.Code != "model_recovering" && report.Code != "model_recovered" && strings.HasPrefix(report.AgentID, "sub-") {
			_, err = notifyParent(r.Context(), store, storeprotocol.JobScope{User: owner, WorkspaceID: report.WorkspaceID, AgentID: report.AgentID}, "Child system failure: "+failureMessage(report.Code), "failure:"+report.NoticeID)
			if err != nil {
				writeAgentToolError(w, err)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

type agentStateBroker struct {
	mu      sync.Mutex
	streams map[centerpolicy.Subject]map[chan protocol.AgentStateChange]struct{}
}

func (b *agentStateBroker) subscribe(user centerpolicy.Subject) (<-chan protocol.AgentStateChange, func()) {
	ch := make(chan protocol.AgentStateChange, 32)
	b.mu.Lock()
	if b.streams == nil {
		b.streams = make(map[centerpolicy.Subject]map[chan protocol.AgentStateChange]struct{})
	}
	if b.streams[user] == nil {
		b.streams[user] = make(map[chan protocol.AgentStateChange]struct{})
	}
	b.streams[user][ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.streams[user], ch)
		if len(b.streams[user]) == 0 {
			delete(b.streams, user)
		}
	}
}

// No node or workspace metadata crosses account boundaries.
func (b *agentStateBroker) invalidate() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, channels := range b.streams {
		for ch := range channels {
			select {
			case ch <- protocol.AgentStateChange{}:
			default:
				delete(channels, ch)
				close(ch)
			}
		}
	}
}

func (b *agentStateBroker) catalog(user centerpolicy.Subject, workspace string) {
	b.publish(user, protocol.AgentStateChange{AgentRef: protocol.AgentRef{WorkspaceID: protocol.WorkspaceID(workspace)}})
}

func (b *agentStateBroker) publish(user centerpolicy.Subject, event protocol.AgentStateChange) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.streams[user] {
		select {
		case ch <- event:
		default:
			// A gap can leave an activity badge stuck forever. End only this
			// subscription so EventSource clears stale observations and reconnects.
			delete(b.streams[user], ch)
			close(ch)
		}
	}
}

func streamAgentState(web *centeroidc.Web, broker *agentStateBroker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		updates, unsubscribe := broker.subscribe(owner)
		defer unsubscribe()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Accel-Buffering", "no")
		control := http.NewResponseController(w)
		write := func(frame string) error {
			if err := control.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return err
			}
			defer control.SetWriteDeadline(time.Time{})
			if _, err := fmt.Fprint(w, frame); err != nil {
				return err
			}
			return control.Flush()
		}
		if err := write(": connected\n\n"); err != nil {
			return
		}
		heartbeat := time.NewTicker(15 * time.Second)
		defer heartbeat.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-heartbeat.C:
				current, err := web.User(r)
				if err != nil || current != owner || write(": heartbeat\n\n") != nil {
					return
				}
			case update, ok := <-updates:
				if !ok {
					return
				}
				if update.AgentID == "" {
					kind := "resync"
					if update.WorkspaceID != "" {
						kind = "catalog"
					}
					if write("event: "+kind+"\ndata: {}\n\n") != nil {
						return
					}
					continue
				}
				body, err := json.Marshal(update)
				if err != nil || write("data: "+string(body)+"\n\n") != nil {
					return
				}
			}
		}
	}
}

func validState(update protocol.AgentStateChange) bool {
	switch update.CompactResult {
	case "", "compacted", "empty", "failed":
	default:
		return false
	}
	switch update.State {
	case protocol.AgentFailed, protocol.AgentRecovering, protocol.AgentThinking, protocol.AgentResponding, protocol.AgentExecuting, protocol.AgentIdle, protocol.AgentStopped, protocol.AgentCompacting:
	default:
		return false
	}
	return true
}

func (b *agentStateBroker) receiver(store *storeclient.Client) func(context.Context, string, protocol.AgentStateChange) {
	return func(ctx context.Context, worker string, update protocol.AgentStateChange) {
		if !validState(update) {
			return
		}
		owner, err := store.ResolveAgentOwner(ctx, storeprotocol.ChatRef{WorkspaceID: string(update.WorkspaceID), AgentID: string(update.AgentID)}, worker)
		if err == nil {
			b.publish(owner, update)
		}
	}
}
