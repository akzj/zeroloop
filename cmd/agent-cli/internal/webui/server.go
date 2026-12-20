package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/apphost"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/protocol"
	"github.com/coder/websocket"
)

type Options struct {
	Addr             string
	IndexHTML        string // live HTML path; empty auto-discovers for hot reload
	DisableHotReload bool   // force embedded/static even when a disk file is found
}

type Server struct {
	App       *apphost.App
	Addr      string
	IndexPath string
	HotReload bool

	mu      sync.Mutex
	clients map[*websocket.Conn]struct{}
}

func New(app *apphost.App, opt Options) *Server {
	if opt.Addr == "" {
		opt.Addr = "127.0.0.1:8787"
	}
	path := ResolveIndexPath(opt.IndexHTML)
	hot := path != "" && !opt.DisableHotReload
	return &Server{
		App: app, Addr: opt.Addr, IndexPath: path, HotReload: hot,
		clients: make(map[*websocket.Conn]struct{}),
	}
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	if s.App.RemoteWorkerEnabled() && !loopbackAddress(s.Addr) {
		return fmt.Errorf("remote worker mode requires a loopback Web UI address")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.serveIndex)
	mux.HandleFunc("/ws", s.serveWS)

	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return err
	}
	httpServer := &http.Server{Handler: mux}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.fanout(ctx)
	go s.watchState(ctx)
	if s.HotReload {
		go s.watchIndex(ctx)
		fmt.Fprintf(s.App.Log, "webui hot-reload enabled (%s)\n", s.IndexPath)
	} else if s.IndexPath != "" {
		fmt.Fprintf(s.App.Log, "webui serving %s (hot-reload off)\n", s.IndexPath)
	} else {
		fmt.Fprintf(s.App.Log, "webui serving embedded index.html\n")
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpServer.Serve(ln)
	}()
	fmt.Fprintf(s.App.Log, "webui listening on http://%s\n", ln.Addr().String())
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdown)
		return ctx.Err()
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

func (s *Server) fanout(ctx context.Context) {
	events, unsub := s.App.Bus.Subscribe(64)
	defer unsub()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if workspace := notificationWorkspace(ev.Payload); workspace == "" || workspace == s.App.ActiveWorkspace() {
				s.broadcast(notifyMsg(ev.Name, ev.Payload))
			}
		}
	}
}

func notificationWorkspace(payload any) protocol.WorkspaceID {
	switch p := payload.(type) {
	case map[string]string:
		return protocol.WorkspaceID(p["workspace_id"])
	case map[string]any:
		switch id := p["workspace_id"].(type) {
		case protocol.WorkspaceID:
			return id
		case string:
			return protocol.WorkspaceID(id)
		}
	}
	return ""
}

func (s *Server) watchIndex(ctx context.Context) {
	var lastMod time.Time
	var lastSize int64
	if st, err := os.Stat(s.IndexPath); err == nil {
		lastMod = st.ModTime()
		lastSize = st.Size()
	}
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			st, err := os.Stat(s.IndexPath)
			if err != nil {
				continue
			}
			if st.ModTime().Equal(lastMod) && st.Size() == lastSize {
				continue
			}
			lastMod = st.ModTime()
			lastSize = st.Size()
			time.Sleep(80 * time.Millisecond)
			if st2, err := os.Stat(s.IndexPath); err == nil {
				lastMod = st2.ModTime()
				lastSize = st2.Size()
			}
			s.broadcast(notifyMsg("ui.reload", map[string]any{
				"path": s.IndexPath,
				"at":   time.Now().UTC().Format(time.RFC3339Nano),
			}))
		}
	}
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	body, err := loadIndex(s.IndexPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func loopbackAddress(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && net.ParseIP(host).IsLoopback()
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	opts := &websocket.AcceptOptions{}
	if s.App.RemoteWorkerEnabled() {
		// Reject DNS aliases (including rebinding to loopback); the default
		// WebSocket origin check also rejects cross-origin browser requests.
		if !loopbackAddress(r.Host) {
			http.Error(w, "worker Web UI requires a loopback Host", http.StatusForbidden)
			return
		}
	} else {
		opts.OriginPatterns = []string{"*"}
	}
	conn, err := websocket.Accept(w, r, opts)
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(3 << 20)

	s.mu.Lock()
	s.clients[conn] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.clients, conn)
		s.mu.Unlock()
	}()

	ctx := r.Context()
	if snap, err := s.App.Snapshot(ctx); err == nil {
		_ = writeJSON(ctx, conn, notifyMsg("snapshot", snap))
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var req Request
		if err := json.Unmarshal(data, &req); err != nil || req.ReqID == "" || req.Action == "" {
			_ = writeJSON(ctx, conn, resErr(req.ReqID, fmt.Errorf("invalid request packet")))
			continue
		}
		result, err := s.handle(ctx, req.Action, req.Payload)
		if err != nil {
			_ = writeJSON(ctx, conn, resErr(req.ReqID, err))
			continue
		}
		_ = writeJSON(ctx, conn, resOK(req.ReqID, result))
	}
}

type agentHistory struct {
	WorkspaceID protocol.WorkspaceID  `json:"workspace_id"`
	AgentID     protocol.AgentID      `json:"agent_id"`
	History     []apphost.HistoryItem `json:"history"`
}

type agentTarget struct {
	WorkspaceID protocol.WorkspaceID `json:"workspace_id"`
	AgentID     protocol.AgentID     `json:"agent_id"`
}

func (s *Server) activeTarget(target agentTarget) (protocol.AgentRef, error) {
	ref := s.App.Active()
	if (target.WorkspaceID != "" && target.WorkspaceID != ref.WorkspaceID) ||
		(target.AgentID != "" && target.AgentID != ref.AgentID) {
		return protocol.AgentRef{}, fmt.Errorf("active workspace or agent changed; select the target again")
	}
	if ref.AgentID == "" {
		return protocol.AgentRef{}, fmt.Errorf("no active agent in workspace %q", ref.WorkspaceID)
	}
	return ref, nil
}

func (s *Server) handle(ctx context.Context, action string, payload json.RawMessage) (any, error) {
	switch action {
	case "snapshot":
		return s.App.Snapshot(ctx)
	case "history":
		var req agentTarget
		if len(payload) != 0 {
			if err := decodeParams(payload, &req); err != nil {
				return nil, err
			}
		}
		if req.AgentID == "" { // Legacy clients receive the active agent's bare history array.
			return s.App.HistoryView(ctx)
		}
		if req.WorkspaceID == "" {
			req.WorkspaceID = s.App.ActiveWorkspace()
		}
		ref := protocol.AgentRef{WorkspaceID: req.WorkspaceID, AgentID: req.AgentID}
		items, err := s.App.HistoryViewFor(ctx, ref)
		return agentHistory{WorkspaceID: ref.WorkspaceID, AgentID: ref.AgentID, History: items}, err
	case "tool_detail":
		var req struct {
			agentTarget
			Seq   history.Seq `json:"seq"`
			JobID string      `json:"job_id"`
		}
		if err := decodeParams(payload, &req); err != nil || (req.Seq == 0 && req.JobID == "") {
			return nil, fmt.Errorf("tool_detail requires seq or job_id")
		}
		ref, err := s.activeTarget(req.agentTarget)
		if err != nil {
			return nil, err
		}
		return s.App.ToolDetailFor(ctx, ref, req.Seq, req.JobID)
	case "llms":
		return s.App.Settings.Summaries(), nil
	case "agents":
		return s.App.AgentCards(ctx), nil
	case "session":
		return s.App.SessionView(), nil
	case "status":
		return s.App.AgentStatus(ctx, s.App.Active())
	case "jobs":
		return s.App.Host.JobsFor(s.App.ActiveWorkspace()).ListJobs(), nil
	case "job":
		var req struct {
			agentTarget
			agentcli.JobReadRequest
		}
		if err := decodeParams(payload, &req); err != nil || req.JobID == "" {
			return nil, fmt.Errorf("job requires job_id")
		}
		ref, err := s.activeTarget(req.agentTarget)
		if err != nil {
			return nil, err
		}
		return s.App.Host.JobsFor(ref.WorkspaceID).ReadJob(req.JobReadRequest)
	case "new_workspace", "use_workspace":
		var p agentTarget
		if err := decodeParams(payload, &p); err != nil || p.WorkspaceID == "" {
			return nil, fmt.Errorf("%s requires workspace_id", action)
		}
		var err error
		if action == "new_workspace" {
			err = s.App.NewWorkspace(ctx, p.WorkspaceID)
		} else {
			err = s.App.SwitchWorkspace(ctx, p.WorkspaceID)
		}
		return s.App.SessionView(), err
	case "new_agent":
		var p struct {
			agentTarget
			LLMID string `json:"llm_id"`
		}
		if err := decodeParams(payload, &p); err != nil || p.AgentID == "" {
			return nil, fmt.Errorf("new_agent requires agent_id")
		}
		if err := s.App.NewAgentFor(ctx, p.WorkspaceID, string(p.AgentID), p.LLMID); err != nil {
			return nil, err
		}
		return s.App.SessionView(), nil
	case "use":
		var p agentTarget
		if err := decodeParams(payload, &p); err != nil || p.AgentID == "" {
			return nil, fmt.Errorf("use requires agent_id")
		}
		if err := s.App.SwitchAgentFor(ctx, p.WorkspaceID, string(p.AgentID)); err != nil {
			return nil, err
		}
		if err := s.App.SaveMeta(); err != nil {
			return nil, err
		}
		return s.App.SessionView(), nil
	case "stop", "compact", "start", "resume":
		var p agentTarget
		if len(payload) != 0 {
			if err := decodeParams(payload, &p); err != nil {
				return nil, err
			}
		}
		ref, err := s.activeTarget(p)
		if err != nil {
			return nil, err
		}
		switch action {
		case "stop":
			return nil, s.App.Engine.Stop(ctx, ref)
		case "compact":
			return s.App.Compact(ctx, ref)
		default:
			if err := s.App.Engine.Resume(ctx, ref); err != nil {
				return nil, err
			}
			go s.runIdle(context.WithoutCancel(ctx), ref)
			return map[string]any{"accepted": true}, nil
		}
	case "compact_window":
		var p struct {
			agentTarget
			Window *int64 `json:"window_tokens"`
		}
		if err := decodeParams(payload, &p); err != nil || p.AgentID == "" || p.Window == nil {
			return nil, fmt.Errorf("compact_window requires agent_id and window_tokens")
		}
		active, err := s.activeTarget(agentTarget{WorkspaceID: p.WorkspaceID})
		if err != nil {
			return nil, err
		}
		ref := protocol.AgentRef{WorkspaceID: active.WorkspaceID, AgentID: p.AgentID}
		if err := s.App.SetCompactWindow(ref, *p.Window); err != nil {
			return nil, err
		}
		return s.App.AgentCardsFor(ctx, ref.WorkspaceID), nil
	case "send":
		var p struct {
			agentTarget
			Text  string `json:"text"`
			Image string `json:"image"`
		}
		if err := decodeParams(payload, &p); err != nil || (p.Text == "" && p.Image == "") {
			return nil, fmt.Errorf("send requires text or image")
		}
		ref, err := s.activeTarget(p.agentTarget)
		if err != nil {
			return nil, err
		}
		if p.Image != "" {
			err = s.App.SendImage(ctx, ref, p.Text, p.Image)
		} else {
			err = s.App.SendAgent(ctx, ref, p.Text)
		}
		if err != nil {
			return nil, err
		}
		go s.runIdle(context.WithoutCancel(ctx), ref)
		return map[string]any{"accepted": true}, nil
	default:
		return nil, fmt.Errorf("unknown action %q", action)
	}
}

func (s *Server) runIdle(ctx context.Context, ref protocol.AgentRef) {
	_, _ = s.App.RunAgentToIdle(ctx, ref)
}

func (s *Server) broadcast(n Notify) {
	s.mu.Lock()
	clients := make([]*websocket.Conn, 0, len(s.clients))
	for conn := range s.clients {
		clients = append(clients, conn)
	}
	s.mu.Unlock()
	for _, conn := range clients {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = writeJSON(ctx, conn, n)
		cancel()
	}
}

func writeJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, data)
}

func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return fmt.Errorf("missing payload")
	}
	return json.Unmarshal(raw, dst)
}
