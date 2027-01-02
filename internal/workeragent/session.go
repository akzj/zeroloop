// Package workeragent hosts the shared inference engine in the Worker process.
package workeragent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/llmcatalog"

	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/protocol"
)

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

type Session struct {
	router           *modelRouter
	catalog          llmcatalog.Catalog
	meter            *usageMeter
	sealedInbox      bool
	closeModel       func()
	tempDir          string
	inboxMu          sync.Mutex
	st               *jsonstore.Store
	eng              engine.Engine
	contextWindow    int64
	autoCompactLimit int64
}

func Open(ctx context.Context, c Config) (*Session, error) {
	if c.MeterUsage {
		c.meter = &usageMeter{origin: c.ToolBaseURL, client: c.ToolHTTP, model: c.Model}
	}
	model, update, closeModel, err := sessionModel(c)
	if err != nil {
		return nil, err
	}
	st, tempDir, err := openSessionStore(ctx, c)
	if err != nil {
		closeModel()
		return nil, err
	}
	if c.meter != nil {
		c.meter.store = st
		c.meter.start(ctx)
	}
	s := &Session{catalog: c.Catalog, meter: c.meter, sealedInbox: c.Images != nil, closeModel: closeModel, tempDir: tempDir, st: st, contextWindow: c.ContextWindow, autoCompactLimit: c.AutoCompactLimit}
	s.router, _ = model.(*modelRouter)
	guard := &guardedModel{intentEnabled: c.IntentEnabled, Model: model, images: c.Images, allowed: make(map[string]bool)}
	for _, tool := range agentToolDefinitions(c) {
		guard.allowed[tool.name] = true
	}
	ready := make(chan struct{})
	handler := agentTools{applyIntent: st.ApplyIntent, replyKeys: c.ReplyKeys, jobs: c.Jobs, listExecutors: c.ListExecutors, post: func(ctx context.Context, ref engine.AgentRef, event engine.Event) (engine.EventSeq, error) {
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
	var reportFailure func(context.Context, engine.AgentRef, string, string) error
	if handler.control != nil {
		reportFailure = handler.control.reportRunFailure
	}
	var limit func(context.Context, engine.AgentRef) (int, error)
	if c.meter != nil {
		limit = c.meter.limit
	}
	var notes func(context.Context, engine.AgentRef) (string, error)
	if c.IntentEnabled {
		notes = st.IntentSnapshot
	}
	opts := engine.Options{
		DeliveryLimit:  centerprotocol.ExecutorSlots,
		DeliveryGroup:  toolDeliveryGroup,
		ContextNotes:   notes,
		WorkspaceLimit: limit, Model: guard, Handler: handler, Store: st, MaxActive: c.MaxActive, UpdateContext: update,
		OnStateChange:    c.OnStateChange,
		ReportRunFailure: reportFailure,
	}
	// projectDeepSeekState ignores non-Messages state and returns nil for Responses.
	if c.Profile == DeepSeekProfile || len(c.Catalog) > 0 {
		opts.ProjectModelState = projectDeepSeekState
	}
	eng, err := engine.New(ctx, opts)
	if err != nil {
		if c.meter != nil {
			c.meter.stop()
			<-c.meter.done
		}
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
func (s *Session) Post(ctx context.Context, msg centerprotocol.InboxDelivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if msg.Lifecycle != "" {
		if !idPattern.MatchString(msg.WorkspaceID) || !idPattern.MatchString(msg.AgentID) || !centerprotocol.ValidInboxBatch([]centerprotocol.InboxDelivery{msg}) {
			return engine.ErrInvalid
		}
		ref := engine.AgentRef{WorkspaceID: engine.WorkspaceID(msg.WorkspaceID), AgentID: engine.AgentID(msg.AgentID)}
		s.inboxMu.Lock()
		defer s.inboxMu.Unlock()
		if err := s.ensureInboxAgent(ctx, ref, msg.Branch); err != nil {
			return err
		}
		return s.eng.SetArchived(ctx, ref, msg.Lifecycle == "archive", msg.WorkspaceSeq)
	}
	if !idPattern.MatchString(msg.WorkspaceID) || !idPattern.MatchString(msg.AgentID) ||
		msg.WorkspaceSeq == 0 || msg.AgentSeq == 0 || msg.Event.ID == "" || len(msg.Event.ID) > 140 || len(msg.Event.Payload) > 64<<10 || (msg.Event.Kind != engine.ExternalEvent && len(msg.Event.Payload) > 48<<10) ||
		(msg.Event.Kind != engine.UserMessage && msg.Event.Kind != engine.ExternalEvent) {
		return engine.ErrInvalid
	}
	if s.sealedInbox && msg.Event.Kind == engine.UserMessage {
		var m centerprotocol.ImageMessage
		if json.Unmarshal(msg.Event.Payload, &m) != nil || m.Text != "" || !m.Images.Valid() || m.Images.Direction != centerprotocol.ChatUser || msg.Event.ID != "chat:"+m.ID || !idPattern.MatchString(m.ID) {
			return engine.ErrInvalid
		}
	}
	ref := engine.AgentRef{WorkspaceID: engine.WorkspaceID(msg.WorkspaceID), AgentID: engine.AgentID(msg.AgentID)}
	s.inboxMu.Lock()
	defer s.inboxMu.Unlock()
	cursor, err := s.readInboxCursor(ctx, msg.WorkspaceID)
	if err != nil {
		return err
	}
	if msg.WorkspaceSeq <= cursor.Through {
		if msg.AgentSeq > cursor.Agents[msg.AgentID] {
			return engine.ErrConflict
		}
		if err := s.st.ConfirmEvent(ctx, ref, msg.Event); err != nil {
			return err
		}
		return s.st.SyncInbox()
	}
	if msg.WorkspaceSeq != cursor.Through+1 || msg.AgentSeq != cursor.Agents[msg.AgentID]+1 {
		return engine.ErrConflict
	}
	if err := s.postInboxEvent(ctx, ref, msg.Event, msg.Branch); err != nil {
		return err
	}
	cursor.Through = msg.WorkspaceSeq
	cursor.Agents[msg.AgentID] = msg.AgentSeq
	return s.st.WriteInbox(ctx, msg.WorkspaceID, cursor)
}

type inboxCursor struct {
	Through uint64            `json:"through_seq"`
	Agents  map[string]uint64 `json:"agents"`
}

func (s *Session) readInboxCursor(ctx context.Context, workspace string) (inboxCursor, error) {
	cursor := inboxCursor{Agents: make(map[string]uint64)}
	err := s.st.ReadInbox(ctx, workspace, &cursor)
	if errors.Is(err, os.ErrNotExist) {
		return cursor, nil
	}
	if err == nil && cursor.Agents == nil {
		return cursor, engine.ErrInvalid
	}
	return cursor, err
}

func (s *Session) postInboxEvent(ctx context.Context, ref engine.AgentRef, event engine.Event, branch *centerprotocol.BranchPoint) error {
	if err := s.ensureInboxAgent(ctx, ref, branch); err != nil {
		return err
	}
	_, err := s.eng.Post(ctx, ref, event)
	return err
}
func (s *Session) ensureInboxAgent(ctx context.Context, ref engine.AgentRef, branch *centerprotocol.BranchPoint) error {
	// Recovery is lazy. A message can be the first time this Worker sees the Agent.
	if _, err := s.st.LoadRuntime(ctx, ref); errors.Is(err, engine.ErrNotFound) {
		if err := s.eng.CreateWorkspace(ctx, ref.WorkspaceID); err != nil && !errors.Is(err, engine.ErrExists) {
			return err
		}
		if branch != nil {
			if !idPattern.MatchString(branch.AgentID) {
				return engine.ErrInvalid
			}
			err = s.st.Fork(ctx, ref, protocol.AgentID(branch.AgentID), branch.MessageID)
			if errors.Is(err, engine.ErrNotFound) {
				err = s.st.CreateUnavailableBranch(ctx, ref)
			}
		} else {
			err = s.eng.CreateAgent(ctx, ref)
		}
		if err != nil && !errors.Is(err, engine.ErrExists) {
			return err
		}
	} else if err != nil {
		return err
	}
	return nil
}

func (s *Session) RequestCompact(ctx context.Context, ref protocol.AgentRef) string {
	if !idPattern.MatchString(string(ref.WorkspaceID)) || !idPattern.MatchString(string(ref.AgentID)) {
		return "unavailable"
	}
	err := s.eng.RequestCompact(ctx, ref)
	switch {
	case err == nil:
		return "accepted"
	case errors.Is(err, engine.ErrNotFound):
		return "empty"
	default:
		return "unavailable"
	}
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
		u, boundaries, err := s.st.ContextInfo(ctx, protocol.AgentRef{WorkspaceID: workspace, AgentID: id})
		if err != nil || (u == nil && len(boundaries) == 0) {
			continue
		}
		if u == nil {
			items = append(items, protocol.AgentContext{AgentID: id, Boundaries: boundaries})
			continue
		}
		total := u.TotalTokens
		if total <= 0 {
			total = u.InputTokens + u.OutputTokens
		}
		window, limit := s.contextWindow, s.autoCompactLimit
		if u.Limits != nil {
			window, limit = u.Limits.Window, u.Limits.AutoCompact
		} else if e, ok := s.catalog[u.Model]; ok {
			window, limit = e.ContextWindow, e.AutoCompact
		}
		items = append(items, protocol.AgentContext{
			Boundaries: boundaries, AgentID: id, Model: u.Model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			TotalTokens: total, CachedTokens: u.CachedTokens, ReasoningTokens: u.ReasoningTokens,
			ContextWindow: window, AutoCompact: limit,
		})
	}
	return items
}

func openSessionStore(ctx context.Context, c Config) (*jsonstore.Store, string, error) {
	stateDir := c.StateDir
	var tempDir string
	var err error
	if stateDir == "" {
		tempDir, err = os.MkdirTemp("", "zeroloop-runtime-")
		if err != nil {
			return nil, "", err
		}
		stateDir = tempDir
	}
	root := filepath.Join(stateDir, "runtime")
	var st *jsonstore.Store
	if c.WorkspaceKeys == nil {
		st, err = jsonstore.Open(root)
	} else {
		st, err = jsonstore.OpenEncrypted(ctx, root, c.WorkspaceKeys, c.MigrateWorkspaceState)
	}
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
	if s.meter != nil {
		s.meter.stop()
		<-s.meter.done
	}
	s.closeModel()
	if s.tempDir != "" {
		return os.RemoveAll(s.tempDir)
	}
	return nil
}

// Control is invoked only for a Center-authorized workspace route.
func (s *Session) Control(ctx context.Context, ref protocol.AgentRef, action string) protocol.AgentSnapshot {
	out := protocol.AgentSnapshot{AgentStateChange: protocol.AgentStateChange{AgentRef: ref, State: protocol.AgentUnknown}, Limit: s.autoCompactLimit}
	if !idPattern.MatchString(string(ref.WorkspaceID)) || !idPattern.MatchString(string(ref.AgentID)) {
		return out
	}
	var err error
	var version uint64
	if v, ok := strings.CutPrefix(action, "resume:"); ok {
		version, err = strconv.ParseUint(v, 10, 64)
		if err != nil {
			return out
		}
		action = "resume"
	}
	switch action {
	case "stop":
		// Serialize first-message creation with stopping an untouched Agent.
		s.inboxMu.Lock()
		err = s.eng.Stop(ctx, ref)
		if errors.Is(err, engine.ErrNotFound) {
			err = s.eng.CreateWorkspace(ctx, ref.WorkspaceID)
			if err == nil || errors.Is(err, engine.ErrExists) {
				err = s.eng.CreateAgent(ctx, ref)
			}
			if err == nil || errors.Is(err, engine.ErrExists) {
				err = s.eng.Stop(ctx, ref)
			}
		}
		s.inboxMu.Unlock()
	case "resume":
		s.inboxMu.Lock()
		defer s.inboxMu.Unlock()
		rec, loadErr := s.st.LoadRuntime(ctx, ref)
		if loadErr == nil && (rec.Checkpoint.ArchiveFence || rec.Checkpoint.LifecycleVersion != 0 && rec.Checkpoint.LifecycleVersion != version) {
			return out
		}
		if loadErr != nil && !errors.Is(loadErr, engine.ErrNotFound) {
			return out
		}
		err = s.eng.Resume(ctx, ref)
		if errors.Is(err, engine.ErrInvalidState) || errors.Is(err, engine.ErrNotFound) {
			err = nil
		}
	case "status":
	default:
		return out
	}
	if err != nil {
		return out
	}
	st, err := s.eng.Status(ctx, ref)
	out.Instance, out.Sequence = st.Instance, st.Sequence
	if s.router != nil && err == nil {
		release, _ := s.router.lastSkills.Load(ref)
		out.LastSkill, _ = release.(string)
	}
	if errors.Is(err, engine.ErrNotFound) {
		out.State = protocol.AgentIdle
		out.CanStop = true
		return out
	}
	if err != nil {
		return out
	}
	out.Revision = st.Revision
	out.Pending, out.Deliveries = st.Pending, st.Deliveries
	out.State = protocol.AgentState(st.State)
	if st.State == engine.Running {
		out.State = st.Activity
	}
	if st.Failure != "" {
		if st.State != engine.Stopped {
			out.State = protocol.AgentFailed
		}
		out.Failure = st.FailureCode
		if out.Failure == "" {
			out.Failure = "internal"
		}
	}
	if rec := st.Recovery; rec != nil && st.State == engine.Idle {
		out.State = protocol.AgentRecovering
		out.Failure, out.RetryAt, out.Attempts = rec.Code, rec.Next, rec.Attempts
	}
	if !st.CompactRetryAt.IsZero() && st.State == engine.Idle {
		out.State, out.Failure, out.RetryAt = protocol.AgentRecovering, "compact_failed", st.CompactRetryAt
	}
	if u := st.ContextUsage; u != nil {
		if u.Limits != nil {
			out.Limit = u.Limits.AutoCompact
		} else if e, ok := s.catalog[u.Model]; ok {
			out.Limit = e.AutoCompact
		}
		out.TotalTokens = u.TotalTokens
		if out.TotalTokens <= 0 {
			out.TotalTokens = u.InputTokens + u.OutputTokens
		}
	}
	if st.StopReason != "" {
		out.StopReason = st.StopReason
		out.RetryAt = st.RetryAfter
	}
	out.CanStop = out.State != protocol.AgentStopped || !out.RetryAt.IsZero()
	out.CanResume = out.State == protocol.AgentStopped || out.State == protocol.AgentRecovering || out.State == protocol.AgentFailed
	out.CanCompact = st.HistoryThrough > 0 && !out.CanResume && st.Activity != protocol.AgentCompacting && st.Recovery == nil
	return out
}
