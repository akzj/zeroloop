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
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/bashrunner"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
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
	BashTimeout   time.Duration
	SyncWait      time.Duration
	Output        io.Writer
	Log           io.Writer
	Color         bool
	Clients       ClientFactories
}

type App struct {
	mu             sync.Mutex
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

	cancelJobs context.CancelFunc
	jobsDone   <-chan struct{}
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
	bus := NewBus()
	router, defaultLLMID, err := BuildRouter(settings, opt.ModelOverride, opt.Clients)
	if err != nil {
		return nil, err
	}
	executor, err := bashrunner.New(opt.Dir, opt.BashTimeout, 64*1024)
	if err != nil {
		return nil, err
	}
	store, err := jsonstore.Open(opt.StatePath)
	if err != nil {
		return nil, err
	}
	host := agentcli.NewHost(executor, opt.Output, agentcli.HostOptions{
		SyncWait: opt.SyncWait,
		Color:    opt.Color,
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
		Host: host, Store: store, Settings: settings, Router: router, Meta: meta,
		DefaultLLMID: defaultLLMID, Workspace: DefaultWorkspace, Bus: bus,
		Clients: opt.Clients, ModelOverride: opt.ModelOverride, Log: opt.Log,
		MetaPath: metaPath,
	}
	for id, agentMeta := range meta.Agents {
		if err := app.bindAgent(id, agentMeta.LLMID); err != nil {
			return nil, fmt.Errorf("restore agent %q: %w", id, err)
		}
	}
	engine, err := zeroloop.New(ctx, zeroloop.Options{
		Workers: 1, Model: router, Handler: host, Store: store, Mailbox: store, Wakeups: wakequeue.New(),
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
	host.SetResolveAgent(func(agentID string) (zeroloop.AgentRef, bool) {
		app.mu.Lock()
		defer app.mu.Unlock()
		if _, ok := app.Meta.Agents[agentID]; !ok {
			return zeroloop.AgentRef{}, false
		}
		return zeroloop.AgentRef{WorkspaceID: app.Workspace, AgentID: zeroloop.AgentID(agentID)}, true
	})
	if _, ok := app.Meta.Agents[DefaultAgentID]; !ok {
		if err := app.EnsureAgent(ctx, DefaultAgentID, defaultLLMID); err != nil {
			_ = app.Close(context.Background())
			return nil, err
		}
	}
	for agentID, agentMeta := range app.Meta.Agents {
		if err := app.EnsureAgent(ctx, agentID, agentMeta.LLMID); err != nil {
			_ = app.Close(context.Background())
			return nil, fmt.Errorf("restore agent %q: %w", agentID, err)
		}
	}
	if app.Meta.ActiveAgent == "" {
		app.Meta.ActiveAgent = DefaultAgentID
	}
	if err := app.SwitchAgent(ctx, app.Meta.ActiveAgent); err != nil {
		if err := app.SwitchAgent(ctx, DefaultAgentID); err != nil {
			_ = app.Close(context.Background())
			return nil, err
		}
	}
	if err := app.SaveMeta(); err != nil {
		_ = app.Close(context.Background())
		return nil, err
	}
	return app, nil
}

func (a *App) Close(ctx context.Context) error {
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
	if err := a.bindAgent(agentID, llmID); err != nil {
		return err
	}
	if err := a.Engine.CreateWorkspace(ctx, a.Workspace); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	ref := zeroloop.AgentRef{WorkspaceID: a.Workspace, AgentID: zeroloop.AgentID(agentID)}
	if err := a.Engine.CreateAgent(ctx, ref); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	a.mu.Lock()
	if a.Meta.Agents == nil {
		a.Meta.Agents = map[string]SessionAgentMeta{}
	}
	meta := a.Meta.Agents[agentID]
	if meta.LLMID != llmID {
		a.Meta.Agents[agentID] = SessionAgentMeta{LLMID: llmID}
	}
	a.mu.Unlock()
	a.Bus.Publish("agents", a.AgentCards(ctx))
	return nil
}

func (a *App) bindAgent(agentID, llmID string) error {
	if err := ValidateAgentID(agentID); err != nil {
		return err
	}
	llm, err := a.Settings.LLM(llmID)
	if err != nil {
		return err
	}
	if err := a.ensureLLM(llm); err != nil {
		return err
	}
	return a.Router.BindAgent(zeroloop.AgentID(agentID), llmID)
}

func (a *App) ensureLLM(llm cliconfig.LLM) error {
	if a.Router.HasLLM(llm.ID) {
		return nil
	}
	override := ""
	if llm.ID == a.DefaultLLMID {
		override = a.ModelOverride
	}
	model, err := NewModelFromLLM(llm, override, a.Clients)
	if err != nil {
		return fmt.Errorf("llm %q: %w", llm.ID, err)
	}
	a.Router.RegisterLLM(llm.ID, model)
	return nil
}

func (a *App) SwitchAgent(ctx context.Context, agentID string) error {
	a.mu.Lock()
	meta, ok := a.Meta.Agents[agentID]
	a.mu.Unlock()
	if !ok {
		return fmt.Errorf("unknown agent %q", agentID)
	}
	if err := a.Router.BindAgent(zeroloop.AgentID(agentID), meta.LLMID); err != nil {
		return err
	}
	ref := zeroloop.AgentRef{WorkspaceID: a.Workspace, AgentID: zeroloop.AgentID(agentID)}
	if _, err := a.Engine.Status(ctx, ref); err != nil {
		return err
	}
	a.mu.Lock()
	a.Agent = ref
	a.Meta.ActiveAgent = agentID
	a.mu.Unlock()
	a.Bus.Publish("session", a.SessionView())
	return nil
}

func (a *App) NewAgent(ctx context.Context, agentID, llmID string) error {
	if llmID == "" {
		llmID = a.DefaultLLMID
	}
	a.mu.Lock()
	_, exists := a.Meta.Agents[agentID]
	a.mu.Unlock()
	if exists {
		return fmt.Errorf("agent %q already exists", agentID)
	}
	if err := a.EnsureAgent(ctx, agentID, llmID); err != nil {
		return err
	}
	if err := a.SwitchAgent(ctx, agentID); err != nil {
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
	return agentcli.Session{Engine: a.Engine, Jobs: a.Host, Agent: a.Active(), Log: a.Log}
}

func (a *App) Send(ctx context.Context, text string) error {
	return a.SendAgent(ctx, a.Active(), text)
}

func (a *App) SendAgent(ctx context.Context, ref zeroloop.AgentRef, text string) error {
	if a.isCompacting(ref) {
		return errCompacting
	}
	session := agentcli.Session{Engine: a.Engine, Agent: ref}
	if err := session.Send(ctx, rand.Text(), text); err != nil {
		return err
	}
	a.Bus.Publish("recv_from", map[string]string{
		"from": agentcli.UserID, "text": text, "agent": string(session.Agent.AgentID),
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
	session := agentcli.Session{Engine: a.Engine, Jobs: a.Host, Agent: ref, Log: a.Log}
	status, err := session.Await(ctx)
	a.Bus.Publish("run.done", map[string]any{
		"agent": ref.AgentID, "status": status, "error": errString(err),
	})
	return status, err
}

func (a *App) AgentStatus(ctx context.Context, ref zeroloop.AgentRef) (map[string]any, error) {
	status, err := a.Engine.Status(ctx, ref)
	if err != nil {
		return nil, err
	}
	id := a.agentLLMID(string(ref.AgentID))
	window, _ := a.compactWindow(ref)
	return map[string]any{"agent": ref.AgentID, "llm": id, "status": status, "context_window_tokens": a.contextWindow(id),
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

func (a *App) agentLLMID(agentID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Meta.Agents[agentID].LLMID
}

func (a *App) AgentsView() []map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]map[string]any, 0, len(a.Meta.Agents))
	for id, meta := range a.Meta.Agents {
		out = append(out, map[string]any{
			"id": id, "llm_id": meta.LLMID, "active": id == a.Meta.ActiveAgent,
		})
	}
	return out
}

// AgentCard is the Web UI's per-agent status snapshot.
type AgentCard struct {
	ID             string           `json:"id"`
	LLMID          string           `json:"llm_id"`
	Status         *zeroloop.Status `json:"status,omitempty"`
	SupportsImages bool             `json:"supports_images,omitempty"`
	ContextWindow  int64            `json:"context_window_tokens,omitempty"`
	Compacting     bool             `json:"compacting,omitempty"`
	CompactWindow  int64            `json:"compact_window_tokens,omitempty"`
	CompactWindows []int64          `json:"compact_windows,omitempty"`
}

func (a *App) AgentCards(ctx context.Context) []AgentCard {
	a.mu.Lock()
	cards := make([]AgentCard, 0, len(a.Meta.Agents))
	for id, meta := range a.Meta.Agents {
		cards = append(cards, AgentCard{ID: id, LLMID: meta.LLMID})
	}
	a.mu.Unlock()
	sort.Slice(cards, func(i, j int) bool { return cards[i].ID < cards[j].ID })
	for i := range cards {
		card := &cards[i]
		card.ContextWindow = a.contextWindow(card.LLMID)
		card.SupportsImages = a.supportsImages(card.LLMID)
		ref := zeroloop.AgentRef{WorkspaceID: a.Workspace, AgentID: zeroloop.AgentID(card.ID)}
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
	return map[string]any{
		"active_agent": a.Meta.ActiveAgent,
		"llm_id":       a.Meta.Agents[a.Meta.ActiveAgent].LLMID,
	}
}

func (a *App) Snapshot(ctx context.Context) (map[string]any, error) {
	ref := a.Active()
	status, err := a.AgentStatus(ctx, ref)
	if err != nil {
		return nil, err
	}
	record, err := a.Store.Load(ctx, ref)
	if err != nil {
		return nil, err
	}
	items, err := a.HistoryViewFor(ctx, ref)
	if err != nil {
		return nil, err
	}
	var exchange any
	if record.Checkpoint.LastExchange != nil {
		exchange = record.Checkpoint.LastExchange
	}
	return map[string]any{
		"session":       map[string]any{"active_agent": ref.AgentID, "llm_id": status["llm"]},
		"agents":        a.AgentCards(ctx),
		"llms":          a.Settings.Summaries(),
		"jobs":          a.Host.ListJobs(),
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
