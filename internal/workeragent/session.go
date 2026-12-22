// Package workeragent hosts the shared inference engine in the Worker process.
package workeragent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/protocol"
)

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

type Session struct {
	closeModel       func()
	tempDir          string
	inboxDir         string
	inboxMu          sync.Mutex
	st               *jsonstore.Store
	eng              zeroloop.Engine
	contextWindow    int64
	autoCompactLimit int64
}

func Open(ctx context.Context, c Config) (*Session, error) {
	model, update, closeModel, err := directModel(c)
	if err != nil {
		return nil, err
	}
	st, tempDir, err := openSessionStore(c.StateDir)
	if err != nil {
		closeModel()
		return nil, err
	}
	stateDir := c.StateDir
	if stateDir == "" {
		stateDir = tempDir
	}
	inboxDir := filepath.Join(stateDir, "runtime", "inbox")
	if err := jsonfile.MakeDir(inboxDir); err != nil {
		closeModel()
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, err
	}
	s := &Session{closeModel: closeModel, tempDir: tempDir, inboxDir: inboxDir, st: st, contextWindow: c.ContextWindow, autoCompactLimit: c.AutoCompactLimit}
	guard := &guardedModel{Model: model, allowed: make(map[string]bool)}
	if c.Jobs != nil {
		guard.allowed[centerprotocol.ToolRunRegisteredTask] = true
	}
	for _, tool := range agentToolDefinitions(c) {
		guard.allowed[tool.name] = true
	}
	ready := make(chan struct{})
	handler := taskTools{jobs: c.Jobs, post: func(ctx context.Context, ref zeroloop.AgentRef, event zeroloop.Event) (zeroloop.EventSeq, error) {
		select {
		case <-ready:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		return s.eng.Post(ctx, ref, event)
	}}
	if c.ToolHTTP != nil {
		handler.control = &toolClient{http: c.ToolHTTP, base: strings.TrimRight(c.ToolBaseURL, "/")}
	}
	maxCalls := 4
	if handler.control != nil {
		maxCalls = 12
	}
	eng, err := zeroloop.New(ctx, zeroloop.Options{
		Model: guard, Handler: handler, Store: st, MaxActive: c.MaxActive, MaxModelCalls: maxCalls, UpdateContext: update,
		OnStateChange: c.OnStateChange,
	})
	if err != nil {
		closeModel()
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, err
	}
	s.eng = eng
	close(ready)
	return s, nil
}

// Post acknowledges the durable mailbox append. Its context belongs to
// delivery only, and may be cancelled while the Agent continues executing.
func (s *Session) Post(ctx context.Context, msg centerstore.InboxDelivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !idPattern.MatchString(msg.WorkspaceID) || !idPattern.MatchString(msg.AgentID) ||
		msg.WorkspaceSeq == 0 || msg.AgentSeq == 0 || msg.Event.ID == "" || len(msg.Event.ID) > 140 || len(msg.Event.Payload) > 48<<10 ||
		(msg.Event.Kind != zeroloop.UserMessage && msg.Event.Kind != zeroloop.ExternalEvent) {
		return zeroloop.ErrInvalid
	}
	ref := zeroloop.AgentRef{WorkspaceID: zeroloop.WorkspaceID(msg.WorkspaceID), AgentID: zeroloop.AgentID(msg.AgentID)}
	s.inboxMu.Lock()
	defer s.inboxMu.Unlock()
	cursor, err := s.readInboxCursor(msg.WorkspaceID)
	if err != nil {
		return err
	}
	if msg.WorkspaceSeq <= cursor.Through {
		if msg.AgentSeq > cursor.Agents[msg.AgentID] {
			return zeroloop.ErrConflict
		}
		return s.st.ConfirmEvent(ctx, ref, msg.Event)
	}
	if msg.WorkspaceSeq != cursor.Through+1 || msg.AgentSeq != cursor.Agents[msg.AgentID]+1 {
		return zeroloop.ErrConflict
	}
	if err := s.postInboxEvent(ctx, ref, msg.Event); err != nil {
		return err
	}
	cursor.Through = msg.WorkspaceSeq
	cursor.Agents[msg.AgentID] = msg.AgentSeq
	return jsonfile.Write(s.inboxCursorPath(msg.WorkspaceID), cursor)
}

type inboxCursor struct {
	Through uint64            `json:"through_seq"`
	Agents  map[string]uint64 `json:"agents"`
}

func (s *Session) inboxCursorPath(workspace string) string {
	return filepath.Join(s.inboxDir, workspace+".json")
}

func (s *Session) readInboxCursor(workspace string) (inboxCursor, error) {
	cursor := inboxCursor{Agents: make(map[string]uint64)}
	err := jsonfile.Read(s.inboxCursorPath(workspace), &cursor)
	if errors.Is(err, os.ErrNotExist) {
		return cursor, nil
	}
	if err == nil && cursor.Agents == nil {
		return cursor, zeroloop.ErrInvalid
	}
	return cursor, err
}

func (s *Session) postInboxEvent(ctx context.Context, ref zeroloop.AgentRef, event zeroloop.Event) error {
	// Recovery is lazy. A message can be the first time this Worker sees the Agent.
	if _, err := s.st.Load(ctx, ref); errors.Is(err, zeroloop.ErrNotFound) {
		if err := s.eng.CreateWorkspace(ctx, ref.WorkspaceID); err != nil && !errors.Is(err, zeroloop.ErrExists) {
			return err
		}
		if err := s.eng.CreateAgent(ctx, ref); err != nil && !errors.Is(err, zeroloop.ErrExists) {
			return err
		}
	} else if err != nil {
		return err
	}
	_, err := s.eng.Post(ctx, ref, event)
	return err
}

// ContextUsage reads the last provider sample without activating an Agent.
func (s *Session) ContextUsage(ctx context.Context, workspace protocol.WorkspaceID, agents []protocol.AgentID) []protocol.AgentContext {
	items := make([]protocol.AgentContext, 0, len(agents))
	if !idPattern.MatchString(string(workspace)) {
		return items
	}
	for _, id := range agents {
		if ctx.Err() != nil {
			break
		}
		if !idPattern.MatchString(string(id)) {
			continue
		}
		u, err := s.st.ContextUsage(ctx, protocol.AgentRef{WorkspaceID: workspace, AgentID: id})
		if err != nil || u == nil {
			continue
		}
		total := u.TotalTokens
		if total <= 0 {
			total = u.InputTokens + u.OutputTokens
		}
		items = append(items, protocol.AgentContext{
			AgentID: id, Model: u.Model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			TotalTokens: total, CachedTokens: u.CachedTokens, ReasoningTokens: u.ReasoningTokens,
			ContextWindow: s.contextWindow, AutoCompact: s.autoCompactLimit,
		})
	}
	return items
}

func openSessionStore(stateDir string) (*jsonstore.Store, string, error) {
	var tempDir string
	var err error
	if stateDir == "" {
		tempDir, err = os.MkdirTemp("", "zeroloop-runtime-")
		if err != nil {
			return nil, "", err
		}
		stateDir = tempDir
	}
	st, err := jsonstore.Open(filepath.Join(stateDir, "runtime"))
	if err != nil && tempDir != "" {
		_ = os.RemoveAll(tempDir)
	}
	return st, tempDir, err
}

func (s *Session) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if err := s.eng.Close(ctx); err != nil {
		return err
	}
	s.closeModel()
	if s.tempDir != "" {
		return os.RemoveAll(s.tempDir)
	}
	return nil
}
