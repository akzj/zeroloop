package apphost

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/internal/workerhub"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/wakequeue"
)

const (
	DefaultAgentID   = "bash"
	DefaultWorkspace = "local"
)

type Options struct {
	Dir           string
	StatePath     string
	ConfigPath    string
	ModelOverride string
	WorkerTarget  string
	WorkerTasks   []string
	WorkerHub     *workerhub.Hub
	Inference     InferenceOptions
	BashTimeout   time.Duration
	SyncWait      time.Duration
	Output        io.Writer
	Log           io.Writer
	Color         bool
	Clients       ClientFactories
}

type App struct {
	mu             sync.Mutex
	selectionMu    sync.Mutex
	compacting     map[zeroloop.AgentRef]bool
	compactAttempt map[zeroloop.AgentRef]compactAttempt

	Engine        zeroloop.Engine
	Host          *agentcli.Host
	Store         *jsonstore.Store
	Settings      cliconfig.Config
	Router        *ModelRouter
	Meta          SessionMeta
	MetaPath      string
	DefaultLLMID  string
	Workspace     zeroloop.WorkspaceID
	Agent         zeroloop.AgentRef
	Bus           *Bus
	Clients       ClientFactories
	ModelOverride string
	Log           io.Writer

	workerTasks    []string
	cancelJobs     context.CancelFunc
	closeInference func()
	jobsDone       <-chan struct{}
}

func Open(ctx context.Context, opt Options) (*App, error) {
	if opt.Dir == "" {
		opt.Dir = "."
	}
	if opt.Output == nil {
		opt.Output = io.Discard
	}
	if opt.Log == nil {
		opt.Log = io.Discard
	}
	// Parallel agents can write tool output and compaction logs at once.
	// Both options may point to the same writer.
	var outputMu sync.Mutex
	opt.Output = lockedWriter{mu: &outputMu, dst: opt.Output}
	opt.Log = lockedWriter{mu: &outputMu, dst: opt.Log}
	if opt.BashTimeout <= 0 {
		opt.BashTimeout = 30 * time.Second
	}
	if opt.Clients.Responses == nil && opt.Clients.Chat == nil {
		opt.Clients = DefaultClients()
	}
	if opt.StatePath == "" {
		opt.StatePath = filepath.Join(opt.Dir, ".zeroloop", "agent.json")
	}
	if err := os.MkdirAll(filepath.Dir(opt.StatePath), 0700); err != nil {
		return nil, err
	}
	settings, err := LoadConfig(opt.ConfigPath)
	if err != nil {
		return nil, err
	}
	var closeInference func()
	opened := false
	if opt.Inference != (InferenceOptions{}) {
		settings, opt.Clients, closeInference, err = withInference(settings, opt.Inference)
		if err != nil {
			return nil, err
		}
		defer func() {
			if !opened {
				closeInference()
			}
		}()
	}
	bus := NewBus()
	executor, workerTasks, err := executionBackend(opt)
	if err != nil {
		return nil, err
	}
	router, defaultLLMID, err := buildRouter(settings, opt.ModelOverride, opt.Clients, workerTasks)
	if err != nil {
		return nil, err
	}
	store, err := jsonstore.Open(opt.StatePath)
	if err != nil {
		return nil, err
	}
	host := agentcli.NewHost(executor, opt.Output, agentcli.HostOptions{
		SyncWait: opt.SyncWait, WorkerMode: len(workerTasks) > 0,
		Color: opt.Color,
		Notify: func(topic string, payload any) {
			bus.Publish(topic, payload)
		},
	})
	if err := recoverInterrupted(ctx, store, store, host); err != nil {
		return nil, err
	}
	metaPath := SessionMetaPath(opt.StatePath)
	meta, err := LoadSessionMeta(metaPath)
	if err != nil {
		return nil, err
	}
	app := &App{
		Host: host, Store: store, Settings: settings, Router: router, Meta: meta, workerTasks: workerTasks,
		DefaultLLMID: defaultLLMID, Workspace: DefaultWorkspace, Bus: bus,
		Clients: opt.Clients, ModelOverride: opt.ModelOverride, Log: opt.Log, closeInference: closeInference,
		MetaPath: metaPath,
	}
	for _, workspace := range app.WorkspaceCards() {
		for id, agentMeta := range app.workspaceMetaLocked(workspace.ID).Agents {
			ref := zeroloop.AgentRef{WorkspaceID: workspace.ID, AgentID: zeroloop.AgentID(id)}
			if err := app.bindAgent(ref, agentMeta.LLMID); err != nil {
				return nil, fmt.Errorf("restore %s/%s: %w", workspace.ID, id, err)
			}
		}
	}
	ready := make(chan struct{})
	engine, err := zeroloop.New(ctx, zeroloop.Options{
		Model: router, Handler: host, Store: store, Mailbox: store,
		Wakeups:       hostWakeups{Wakeups: wakequeue.New(), ready: ready},
		UpdateContext: app.autoCompact,
	})
	if err != nil {
		return nil, err
	}
	app.Engine = engine
	host.SetPoster(engine)
	jobsCtx, cancelJobs := context.WithCancel(ctx)
	jobsDone := make(chan struct{})
	go func() {
		defer close(jobsDone)
		host.Run(jobsCtx)
	}()

	app.cancelJobs, app.jobsDone = cancelJobs, jobsDone
	host.SetResolveAgent(app.resolvePeer)
	for _, workspace := range app.WorkspaceCards() {
		group := app.workspaceMetaLocked(workspace.ID)
		if workspace.ID == app.defaultWorkspace() {
			if _, ok := group.Agents[DefaultAgentID]; !ok {
				if err := app.ensureAgent(ctx, zeroloop.AgentRef{WorkspaceID: workspace.ID, AgentID: DefaultAgentID}, defaultLLMID); err != nil {
					_ = app.Close(context.Background())
					return nil, err
				}
			}
		}
		for id, agentMeta := range group.Agents {
			if err := app.ensureAgent(ctx, zeroloop.AgentRef{WorkspaceID: workspace.ID, AgentID: zeroloop.AgentID(id)}, agentMeta.LLMID); err != nil {
				_ = app.Close(context.Background())
				return nil, fmt.Errorf("restore %s/%s: %w", workspace.ID, id, err)
			}
		}
	}
	selected := zeroloop.WorkspaceID(meta.ActiveWorkspace)
	if selected == "" || !app.hasWorkspaceLocked(selected) {
		selected = DefaultWorkspace
	}
	if err := app.selectWorkspace(ctx, selected); err != nil {
		_ = app.Close(context.Background())
		return nil, err
	}
	if err := app.SaveMeta(); err != nil {
		_ = app.Close(context.Background())
		return nil, err
	}
	close(ready)
	opened = true
	return app, nil
}

type lockedWriter struct {
	mu  *sync.Mutex
	dst io.Writer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dst.Write(p)
}

// Recovery may enqueue agents during Engine.New. Delay dispatch until their
// host dependencies and session metadata are ready.
type hostWakeups struct {
	zeroloop.Wakeups
	ready <-chan struct{}
}

func (w hostWakeups) Next(ctx context.Context) (zeroloop.AgentRef, error) {
	select {
	case <-w.ready:
		return w.Wakeups.Next(ctx)
	case <-ctx.Done():
		return zeroloop.AgentRef{}, ctx.Err()
	}
}

func (a *App) Close(ctx context.Context) error {
	if a.closeInference != nil {
		defer a.closeInference()
	}
	// Stop host jobs first so in-flight bash work can post job_finished /
	// interrupted outcomes into the mailbox before the engine parks agents.
	if a.cancelJobs != nil {
		a.cancelJobs()
	}
	var err error
	if a.jobsDone != nil {
		select {
		case <-a.jobsDone:
		case <-ctx.Done():
			err = errors.Join(err, ctx.Err())
		case <-time.After(5 * time.Second):
		}
	}
	if a.Engine != nil {
		err = errors.Join(err, a.Engine.Close(ctx))
	}
	if saveErr := a.SaveMeta(); saveErr != nil {
		err = errors.Join(err, saveErr)
	}
	return err
}

func (a *App) SaveMeta() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return SaveSessionMeta(a.MetaPath, a.Meta)
}

func (a *App) EnsureAgent(ctx context.Context, agentID, llmID string) error {
	return a.ensureAgent(ctx, zeroloop.AgentRef{WorkspaceID: a.ActiveWorkspace(), AgentID: zeroloop.AgentID(agentID)}, llmID)
}

func (a *App) ensureAgent(ctx context.Context, ref zeroloop.AgentRef, llmID string) error {
	if err := a.bindAgent(ref, llmID); err != nil {
		return err
	}
	if err := a.Engine.CreateWorkspace(ctx, ref.WorkspaceID); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	if err := a.Engine.CreateAgent(ctx, ref); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	group := a.workspaceMetaLocked(ref.WorkspaceID)
	if group.Agents == nil {
		group.Agents = map[string]SessionAgentMeta{}
	}
	id := string(ref.AgentID)
	if group.Agents[id].LLMID != llmID {
		group.Agents[id] = SessionAgentMeta{LLMID: llmID}
	}
	a.setWorkspaceMetaLocked(ref.WorkspaceID, group)
	return nil
}

func (a *App) bindAgent(ref zeroloop.AgentRef, llmID string) error {
	if err := ValidateAgentID(string(ref.AgentID)); err != nil {
		return err
	}
	llm, err := a.Settings.LLM(llmID)
	if err != nil {
		return err
	}
	if err := a.ensureLLM(llm); err != nil {
		return err
	}
	return a.Router.BindAgent(ref, llmID)
}

func (a *App) ensureLLM(llm cliconfig.LLM) error {
	if a.Router.HasLLM(llm.ID) {
		return nil
	}
	override := ""
	if llm.ID == a.DefaultLLMID {
		override = a.ModelOverride
	}
	model, err := newModelFromLLM(llm, override, a.Clients, a.workerTasks)
	if err != nil {
		return fmt.Errorf("llm %q: %w", llm.ID, err)
	}
	a.Router.RegisterLLM(llm.ID, model)
	return nil
}

func (a *App) SwitchAgent(ctx context.Context, agentID string) error {
	return a.SwitchAgentFor(ctx, "", agentID)
}

func (a *App) SwitchAgentFor(ctx context.Context, workspace zeroloop.WorkspaceID, agentID string) error {
	a.selectionMu.Lock()
	defer a.selectionMu.Unlock()
	workspace, err := a.selectionWorkspace(workspace)
	if err != nil {
		return err
	}
	return a.selectAgent(ctx, zeroloop.AgentRef{WorkspaceID: workspace, AgentID: zeroloop.AgentID(agentID)})
}

func (a *App) selectAgent(ctx context.Context, ref zeroloop.AgentRef) error {
	a.mu.Lock()
	_, ok := a.workspaceMetaLocked(ref.WorkspaceID).Agents[string(ref.AgentID)]
	a.mu.Unlock()
	if !ok {
		return fmt.Errorf("unknown agent %q in workspace %q", ref.AgentID, ref.WorkspaceID)
	}
	if _, err := a.Engine.Status(ctx, ref); err != nil {
		return err
	}
	a.mu.Lock()
	a.setSelectionLocked(ref)
	a.mu.Unlock()
	return nil
}

// setSelectionLocked also represents an empty workspace by leaving AgentID unset.
func (a *App) setSelectionLocked(ref zeroloop.AgentRef) {
	a.Agent = ref
	group := a.workspaceMetaLocked(ref.WorkspaceID)
	group.ActiveAgent = string(ref.AgentID)
	if group.Agents == nil {
		group.Agents = make(map[string]SessionAgentMeta)
	}
	a.setWorkspaceMetaLocked(ref.WorkspaceID, group)
	a.Meta.ActiveWorkspace = string(ref.WorkspaceID)
	a.Bus.Publish("session", a.sessionViewLocked(ref))
}

func (a *App) NewAgent(ctx context.Context, agentID, llmID string) error {
	return a.NewAgentFor(ctx, "", agentID, llmID)
}

func (a *App) NewAgentFor(ctx context.Context, workspace zeroloop.WorkspaceID, agentID, llmID string) error {
	a.selectionMu.Lock()
	defer a.selectionMu.Unlock()
	workspace, err := a.selectionWorkspace(workspace)
	if err != nil {
		return err
	}
	if llmID == "" {
		llmID = a.DefaultLLMID
	}
	a.mu.Lock()
	_, exists := a.workspaceMetaLocked(workspace).Agents[agentID]
	a.mu.Unlock()
	if exists {
		return fmt.Errorf("agent %q already exists in workspace %q", agentID, workspace)
	}
	ref := zeroloop.AgentRef{WorkspaceID: workspace, AgentID: zeroloop.AgentID(agentID)}
	if err := a.ensureAgent(ctx, ref, llmID); err != nil {
		return err
	}
	if err := a.selectAgent(ctx, ref); err != nil {
		return err
	}
	return a.SaveMeta()
}

func (a *App) Active() zeroloop.AgentRef {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Agent
}

func (a *App) Session() agentcli.Session {
	return a.sessionFor(a.Active())
}

func (a *App) sessionFor(ref zeroloop.AgentRef) agentcli.Session {
	return agentcli.Session{Engine: a.Engine, Jobs: a.Host.SessionJobs(ref), Agent: ref, Log: a.Log}
}

func (a *App) Send(ctx context.Context, text string) error {
	return a.SendAgent(ctx, a.Active(), text)
}

func (a *App) SendAgent(ctx context.Context, ref zeroloop.AgentRef, text string) error {
	if ref.AgentID == "" {
		return fmt.Errorf("no active agent in workspace %q", ref.WorkspaceID)
	}
	if a.isCompacting(ref) {
		return errCompacting
	}
	session := agentcli.Session{Engine: a.Engine, Agent: ref}
	if err := session.Send(ctx, rand.Text(), text); err != nil {
		return err
	}
	a.Bus.Publish("recv_from", map[string]string{
		"from": agentcli.UserID, "text": text, "agent": string(ref.AgentID), "workspace_id": string(ref.WorkspaceID),
	})
	return nil
}

// RunToIdle waits until the active agent is idle (same semantics as CLI Await).
func (a *App) RunToIdle(ctx context.Context) (zeroloop.Status, error) {
	session := a.Session()
	return a.RunAgentToIdle(ctx, session.Agent)
}

// RunAgentToIdle keeps the target fixed even when another agent is selected.
func (a *App) RunAgentToIdle(ctx context.Context, ref zeroloop.AgentRef) (zeroloop.Status, error) {
	session := a.sessionFor(ref)
	status, err := session.Await(ctx)
	a.Bus.Publish("run.done", map[string]any{
		"workspace_id": ref.WorkspaceID, "agent": ref.AgentID, "status": status, "error": errString(err),
	})
	return status, err
}

func (a *App) AgentStatus(ctx context.Context, ref zeroloop.AgentRef) (map[string]any, error) {
	if ref.AgentID == "" {
		return nil, nil
	}
	status, err := a.Engine.Status(ctx, ref)
	if err != nil {
		return nil, err
	}
	id := a.agentLLMID(ref)
	window, _ := a.compactWindow(ref)
	return map[string]any{"workspace_id": ref.WorkspaceID, "agent": ref.AgentID, "llm": id, "status": status, "context_window_tokens": a.contextWindow(id),
		"compacting": a.isCompacting(ref), "compact_window_tokens": window}, nil
}

func (a *App) contextWindow(id string) int64 {
	llm, err := a.Settings.LLM(id)
	if err != nil {
		return 0
	}
	// A command-line model override can select a different context window.
	if id == a.DefaultLLMID && a.ModelOverride != "" && a.ModelOverride != llm.Model {
		return 0
	}
	return llm.ContextWindowTokens
}

func (a *App) agentLLMID(ref zeroloop.AgentRef) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.workspaceMetaLocked(ref.WorkspaceID).Agents[string(ref.AgentID)].LLMID
}

func (a *App) AgentsView() []map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	group := a.workspaceMetaLocked(a.Agent.WorkspaceID)
	out := make([]map[string]any, 0, len(group.Agents))
	for id, meta := range group.Agents {
		out = append(out, map[string]any{
			"id": id, "llm_id": meta.LLMID, "active": id == group.ActiveAgent,
		})
	}
	return out
}

// AgentCard is the Web UI's per-agent status snapshot.
type AgentCard struct {
	WorkspaceID    zeroloop.WorkspaceID `json:"workspace_id"`
	ID             string               `json:"id"`
	LLMID          string               `json:"llm_id"`
	Status         *zeroloop.Status     `json:"status,omitempty"`
	SupportsImages bool                 `json:"supports_images,omitempty"`
	ContextWindow  int64                `json:"context_window_tokens,omitempty"`
	Compacting     bool                 `json:"compacting,omitempty"`
	CompactWindow  int64                `json:"compact_window_tokens,omitempty"`
	CompactWindows []int64              `json:"compact_windows,omitempty"`
}

func (a *App) AgentCards(ctx context.Context) []AgentCard {
	return a.AgentCardsFor(ctx, a.ActiveWorkspace())
}

func (a *App) AgentCardsFor(ctx context.Context, workspace zeroloop.WorkspaceID) []AgentCard {
	a.mu.Lock()
	group := a.workspaceMetaLocked(workspace)
	cards := make([]AgentCard, 0, len(group.Agents))
	for id, meta := range group.Agents {
		cards = append(cards, AgentCard{WorkspaceID: workspace, ID: id, LLMID: meta.LLMID})
	}
	a.mu.Unlock()
	sort.Slice(cards, func(i, j int) bool { return cards[i].ID < cards[j].ID })
	for i := range cards {
		card := &cards[i]
		card.ContextWindow = a.contextWindow(card.LLMID)
		card.SupportsImages = a.supportsImages(card.LLMID)
		ref := zeroloop.AgentRef{WorkspaceID: workspace, AgentID: zeroloop.AgentID(card.ID)}
		card.Compacting = a.isCompacting(ref)
		card.CompactWindow, card.CompactWindows = a.compactWindow(ref)
		if status, err := a.Engine.Status(ctx, ref); err == nil {
			card.Status = &status
		}
	}
	return cards
}

func (a *App) SessionView() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionViewLocked(a.Agent)
}

func (a *App) sessionViewLocked(ref zeroloop.AgentRef) map[string]any {
	return map[string]any{
		"workspace_id": ref.WorkspaceID,
		"active_agent": ref.AgentID,
		"llm_id":       a.workspaceMetaLocked(ref.WorkspaceID).Agents[string(ref.AgentID)].LLMID,
		"workspaces":   a.workspaceCardsLocked(),
	}
}

func (a *App) Snapshot(ctx context.Context) (map[string]any, error) {
	ref := a.Active()
	status, err := a.AgentStatus(ctx, ref)
	if err != nil {
		return nil, err
	}
	items := []HistoryItem{}
	var exchange any
	if ref.AgentID != "" {
		record, err := a.Store.Load(ctx, ref)
		if err != nil {
			return nil, err
		}
		items, err = a.HistoryViewFor(ctx, ref)
		if err != nil {
			return nil, err
		}
		if record.Checkpoint.LastExchange != nil {
			exchange = record.Checkpoint.LastExchange
		}
	}
	a.mu.Lock()
	session := a.sessionViewLocked(ref)
	a.mu.Unlock()
	return map[string]any{
		"session":       session,
		"agents":        a.AgentCardsFor(ctx, ref.WorkspaceID),
		"llms":          a.Settings.Summaries(),
		"jobs":          a.Host.JobsFor(ref.WorkspaceID).ListJobs(),
		"status":        status,
		"history":       items,
		"last_exchange": exchange,
	}, nil
}

func recoverInterrupted(ctx context.Context, store zeroloop.Store, mailbox zeroloop.Mailbox, host agentcli.Recovery) error {
	refs, err := store.ListAgents(ctx)
	if err != nil {
		return err
	}
	for _, existing := range refs {
		record, err := store.Load(ctx, existing)
		if err != nil {
			return err
		}
		pending, err := mailbox.ReadAfter(ctx, existing, record.Checkpoint.ConsumedThrough)
		if err != nil {
			return err
		}
		for _, event := range host.Recover(existing, record, pending) {
			if _, err := mailbox.Append(ctx, existing, event); err != nil {
				return fmt.Errorf("record interrupted Bash call: %w", err)
			}
		}
	}
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ColorEnabled reports whether writer looks like a color-capable TTY.
func ColorEnabled(out io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	file, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// MustJSON is a tiny helper for tests/debug.
func MustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
