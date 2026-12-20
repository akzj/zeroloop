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
			s.broadcast(notifyMsg(ev.Name, ev.Payload))
		}
	}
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

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"*"},
	})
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

func (s *Server) handle(ctx context.Context, action string, payload json.RawMessage) (any, error) {
	switch action {
	case "snapshot":
		return s.App.Snapshot(ctx)
	case "history":
		return s.App.HistoryView(ctx)
	case "tool_detail":
		var req struct {
			Seq   history.Seq `json:"seq"`
			JobID string      `json:"job_id"`
		}
		if err := decodeParams(payload, &req); err != nil || (req.Seq == 0 && req.JobID == "") {
			return nil, fmt.Errorf("tool_detail requires seq or job_id")
		}
		return s.App.ToolDetail(ctx, req.Seq, req.JobID)
	case "llms":
		return s.App.Settings.Summaries(), nil
	case "agents":
		return s.App.AgentCards(ctx), nil
	case "session":
		return s.App.SessionView(), nil
	case "status":
		return s.App.AgentStatus(ctx, s.App.Active())
	case "jobs":
		return s.App.Host.ListJobs(), nil
	case "job":
		var req agentcli.JobReadRequest
		if err := decodeParams(payload, &req); err != nil || req.JobID == "" {
			return nil, fmt.Errorf("job requires job_id")
		}
		return s.App.Host.ReadJob(req)
	case "new_agent":
		var p struct {
			AgentID string `json:"agent_id"`
			LLMID   string `json:"llm_id"`
		}
		if err := decodeParams(payload, &p); err != nil || p.AgentID == "" {
			return nil, fmt.Errorf("new_agent requires agent_id")
		}
		if err := s.App.NewAgent(ctx, p.AgentID, p.LLMID); err != nil {
			return nil, err
		}
		return s.App.SessionView(), nil
	case "use":
		var p struct {
			AgentID string `json:"agent_id"`
		}
		if err := decodeParams(payload, &p); err != nil || p.AgentID == "" {
			return nil, fmt.Errorf("use requires agent_id")
		}
		if err := s.App.SwitchAgent(ctx, p.AgentID); err != nil {
			return nil, err
		}
		if err := s.App.SaveMeta(); err != nil {
			return nil, err
		}
		return s.App.SessionView(), nil
	case "stop":
		return nil, s.App.Engine.Stop(ctx, s.App.Active())
	case "compact":
		result, err := s.App.Compact(ctx, s.App.Active())
		if err != nil {
			return nil, err
		}
		return result, nil
	case "compact_window":
		var p struct {
			AgentID string `json:"agent_id"`
			Window  *int64 `json:"window_tokens"`
		}
		if err := decodeParams(payload, &p); err != nil || p.AgentID == "" || p.Window == nil {
			return nil, fmt.Errorf("compact_window requires agent_id and window_tokens")
		}
		ref := protocol.AgentRef{WorkspaceID: s.App.Workspace, AgentID: protocol.AgentID(p.AgentID)}
		if err := s.App.SetCompactWindow(ref, *p.Window); err != nil {
			return nil, err
		}
		return s.App.AgentCards(ctx), nil
	case "start", "resume":
		ref := s.App.Active()
		if err := s.App.Engine.Resume(ctx, ref); err != nil {
			return nil, err
		}
		go s.runIdle(context.WithoutCancel(ctx), ref)
		return map[string]any{"accepted": true}, nil
	case "send":
		var p struct {
			Text    string `json:"text"`
			Image   string `json:"image"`
			AgentID string `json:"agent_id"`
		}
		if err := decodeParams(payload, &p); err != nil || (p.Text == "" && p.Image == "") {
			return nil, fmt.Errorf("send requires text or image")
		}
		ref := s.App.Active()
		if p.AgentID != "" && p.AgentID != string(ref.AgentID) {
			return nil, fmt.Errorf("active agent changed; retry after selecting the target")
		}
		var err error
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
