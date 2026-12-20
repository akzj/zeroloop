package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/apphost"
	"github.com/coder/websocket"
)

type Server struct {
	App  *apphost.App
	Addr string

	mu      sync.Mutex
	clients map[*websocket.Conn]struct{}
}

func New(app *apphost.App, addr string) *Server {
	if addr == "" {
		addr = "127.0.0.1:8787"
	}
	return &Server{App: app, Addr: addr, clients: make(map[*websocket.Conn]struct{})}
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
	go s.fanout(ctx)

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
			s.broadcast(eventMsg(ev.Name, ev.Payload))
		}
	}
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"*"},
	})
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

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
		_ = writeJSON(ctx, conn, eventMsg("snapshot", snap))
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var env Envelope
		if err := json.Unmarshal(data, &env); err != nil || env.Type != "req" {
			_ = writeJSON(ctx, conn, resErr(env.ID, fmt.Errorf("invalid request envelope")))
			continue
		}
		result, err := s.handle(ctx, env)
		if err != nil {
			_ = writeJSON(ctx, conn, resErr(env.ID, err))
			continue
		}
		_ = writeJSON(ctx, conn, resOK(env.ID, result))
	}
}

func (s *Server) handle(ctx context.Context, env Envelope) (any, error) {
	switch env.Method {
	case "snapshot":
		return s.App.Snapshot(ctx)
	case "llms":
		return s.App.Settings.Summaries(), nil
	case "agents":
		return s.App.AgentsView(), nil
	case "session":
		return s.App.SessionView(), nil
	case "status":
		st, err := s.App.Engine.Status(ctx, s.App.Active())
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"agent": s.App.Active().AgentID, "status": st,
			"llm": s.App.SessionView()["llm_id"],
		}, nil
	case "jobs":
		return s.App.Host.ListJobs(), nil
	case "job":
		var req agentcli.JobReadRequest
		if err := decodeParams(env.Params, &req); err != nil || req.JobID == "" {
			return nil, fmt.Errorf("job requires job_id")
		}
		return s.App.Host.ReadJob(req)
	case "new_agent":
		var p struct {
			AgentID string `json:"agent_id"`
			LLMID   string `json:"llm_id"`
		}
		if err := decodeParams(env.Params, &p); err != nil || p.AgentID == "" {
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
		if err := decodeParams(env.Params, &p); err != nil || p.AgentID == "" {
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
	case "start", "resume":
		if err := s.App.Engine.Resume(ctx, s.App.Active()); err != nil {
			return nil, err
		}
		go s.runIdle(context.WithoutCancel(ctx))
		return map[string]any{"accepted": true}, nil
	case "send":
		var p struct {
			Text string `json:"text"`
		}
		if err := decodeParams(env.Params, &p); err != nil || p.Text == "" {
			return nil, fmt.Errorf("send requires text")
		}
		if err := s.App.Send(ctx, p.Text); err != nil {
			return nil, err
		}
		go s.runIdle(context.WithoutCancel(ctx))
		return map[string]any{"accepted": true}, nil
	default:
		return nil, fmt.Errorf("unknown method %q", env.Method)
	}
}

func (s *Server) runIdle(ctx context.Context) {
	_, _ = s.App.RunToIdle(ctx)
}

func (s *Server) broadcast(env Envelope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.clients {
		_ = writeJSON(context.Background(), conn, env)
	}
}

func writeJSON(ctx context.Context, conn *websocket.Conn, env Envelope) error {
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, data)
}

func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return fmt.Errorf("missing params")
	}
	return json.Unmarshal(raw, dst)
}
