// Package workeragent hosts the shared inference engine in the Worker process.
// Center WSS drives turns through Session; Center never runs the model.
package workeragent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerworker"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/wakequeue"
)

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

type turn struct {
	zeroloop.AgentRef
	Text      string
	FromAgent string
}

// Session is a long-lived in-process engine with memory history keyed by
// (workspace_id, agent_id). One turn at a time; callers must not overlap Turn.
type Session struct {
	cfg        Config
	modelGuard *guardedModel
	closeModel func()
	st         *jsonstore.Store
	eng        zeroloop.Engine
	turns      atomic.Uint64
	owner      atomic.Value // centerpolicy.Subject for the active turn
	centerTurn atomic.Value // string
	delivered  atomic.Bool
}

// Open builds the model client and engine once for the Worker process lifetime.
func Open(ctx context.Context, c Config) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	model, updateContext, closeModel, err := directModel(c)
	if err != nil {
		return nil, err
	}
	modelGuard := &guardedModel{Model: model, budget: 4, allowed: make(map[string]bool)}
	if c.Jobs != nil {
		modelGuard.allowed[taskTool] = true
	}
	for _, tool := range agentToolDefinitions(c) {
		modelGuard.allowed[tool.name] = true
	}
	var tools *toolClient
	if c.ToolHTTP != nil {
		tools = &toolClient{http: c.ToolHTTP, base: strings.TrimRight(c.ToolBaseURL, "/")}
		modelGuard.budget = 12
	}
	st, err := openSessionStore(c.StateDir)
	if err != nil {
		closeModel()
		return nil, err
	}
	s := &Session{cfg: c, modelGuard: modelGuard, closeModel: closeModel, st: st}
	s.owner.Store(centerpolicy.Subject{})
	s.centerTurn.Store("")
	handler := taskTools{
		jobs: c.Jobs,
		post: func(ctx context.Context, ref zeroloop.AgentRef, ev zeroloop.Event) (zeroloop.EventSeq, error) {
			return s.eng.Post(ctx, ref, ev)
		},
		owner: func() centerpolicy.Subject {
			v, _ := s.owner.Load().(centerpolicy.Subject)
			return v
		},
		control:       tools,
		turnID:        func() string { return s.centerTurn.Load().(string) },
		markDelivered: func() { s.delivered.Store(true); modelGuard.hasText.Store(true) },
	}
	eng, err := zeroloop.New(ctx, zeroloop.Options{
		Model: modelGuard, Handler: handler, Store: st, Mailbox: st,
		Wakeups: wakequeue.New(), UpdateContext: updateContext,
	})
	if err != nil {
		closeModel()
		return nil, errors.New("could not initialize inference engine")
	}
	s.eng = eng
	return s, nil
}

// Turn runs one user message through the engine and returns assistant text.
func (s *Session) Turn(ctx context.Context, workspaceID, agentID, text string, owner centerpolicy.Subject) (string, error) {
	if s == nil || s.eng == nil {
		return "", errors.New("inference session unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !idPattern.MatchString(workspaceID) || !idPattern.MatchString(agentID) ||
		strings.TrimSpace(text) == "" || len(text) > 8<<10 {
		return "", errors.New("expected workspace_id, agent_id and non-empty text up to 8 KiB")
	}
	n := s.turns.Add(1)
	s.owner.Store(owner)
	s.centerTurn.Store(centerworker.TurnID(ctx))
	s.delivered.Store(false)
	s.modelGuard.calls.Store(0)
	s.modelGuard.hasText.Store(false)
	turnCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	text, err := reply(turnCtx, s.eng, s.st, turn{
		AgentRef:  zeroloop.AgentRef{WorkspaceID: zeroloop.WorkspaceID(workspaceID), AgentID: zeroloop.AgentID(agentID)},
		Text:      text,
		FromAgent: centerworker.FromAgent(ctx),
	}, n, &s.delivered)
	return text, err
}

func openSessionStore(stateDir string) (*jsonstore.Store, error) {
	if stateDir == "" {
		return jsonstore.NewMemory(), nil
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, errors.New("could not create worker state directory")
	}
	st, err := jsonstore.Open(filepath.Join(stateDir, "session.json"))
	if err != nil {
		return nil, errors.New("could not open worker session store")
	}
	return st, nil
}

// Close stops the engine and releases the model HTTP client.
func (s *Session) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	var first error
	if s.eng != nil {
		closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if err := s.eng.Close(closeCtx); err != nil {
			first = errors.New("could not stop inference engine")
		}
		cancel()
		s.eng = nil
	}
	if s.closeModel != nil {
		s.closeModel()
		s.closeModel = nil
	}
	return first
}

func reply(ctx context.Context, eng zeroloop.Engine, st *jsonstore.Store, req turn, n uint64, delivered *atomic.Bool) (string, error) {
	ref := req.AgentRef
	if err := eng.CreateWorkspace(ctx, ref.WorkspaceID); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return "", errors.New("could not create workspace")
	}
	if err := eng.CreateAgent(ctx, ref); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return "", errors.New("could not create agent")
	}
	before, err := st.Load(ctx, ref)
	if err != nil {
		return "", errors.New("could not read agent checkpoint")
	}
	payload, _ := json.Marshal(req.Text)
	kind := zeroloop.UserMessage
	if req.FromAgent != "" {
		payload, _ = json.Marshal(map[string]string{"type": "recv_from", "from": req.FromAgent, "text": req.Text})
		kind = zeroloop.ExternalEvent
	}
	if _, err := eng.Post(ctx, ref, zeroloop.Event{ID: fmt.Sprintf("%d-%d", time.Now().UnixNano(), n), Kind: kind, Payload: payload}); err != nil {
		return "", errors.New("could not post user message")
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := eng.Status(ctx, ref)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil || status.Failure != "" || status.State == zeroloop.Stopped {
			return "", errors.New("inference turn failed")
		}
		if status.State == zeroloop.Waiting && status.Pending == 0 {
			after, err := st.Load(ctx, ref)
			if err != nil {
				return "", errors.New("could not read completed checkpoint")
			}
			entries, err := st.ReadHistory(ctx, ref, before.Checkpoint.HistoryThrough, after.Checkpoint.HistoryThrough)
			if err != nil {
				return "", errors.New("could not read completed reply")
			}
			var text []string
			for _, entry := range entries {
				if entry.Kind == zeroloop.AssistantMessage {
					var chunk string
					if json.Unmarshal(entry.Payload, &chunk) != nil {
						return "", errors.New("invalid model reply")
					}
					text = append(text, chunk)
				}
			}
			if joined := strings.Join(text, "\n"); strings.TrimSpace(joined) != "" {
				return joined, nil
			}
			if delivered.Load() {
				return "", centerworker.ErrReplyDelivered
			}
			return "", errors.New("model returned no text")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}
