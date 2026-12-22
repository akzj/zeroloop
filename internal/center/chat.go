package center

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
)

var chatID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)
var chatName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func mountChatAPI(m *http.ServeMux, web *centeroidc.Web, st *centerstoreunix.Client) {
	m.HandleFunc("GET /v1/workspaces", chatListWorkspaces(web, st))
	m.HandleFunc("POST /v1/workspaces", chatCreateWorkspace(web, st))
	m.HandleFunc("GET /v1/workspaces/{id}/agents", chatListAgents(web, st))
	m.HandleFunc("POST /v1/workspaces/{id}/agents", chatCreateAgent(web, st))
	m.HandleFunc("GET /v1/workspaces/{id}/agents/{aid}/tool-calls", chatListToolCalls(web, st))
	m.HandleFunc("GET /v1/workspaces/{id}/agents/{aid}/messages", chatListMessages(web, st))
	m.HandleFunc("POST /v1/workspaces/{id}/agents/{aid}/messages", chatPostMessage(web, st))
}

func chatRequireUser(web *centeroidc.Web, out http.ResponseWriter, r *http.Request) (centerpolicy.Subject, bool) {
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	sub, err := web.User(r)
	if err != nil {
		http.Error(out, "login required", http.StatusUnauthorized)
		return centerpolicy.Subject{}, false
	}
	if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
		return centerpolicy.Subject{}, false
	}
	return sub, true
}

func chatWriteJSON(out http.ResponseWriter, v any) {
	out.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(out).Encode(v)
}

func chatWriteStoreErr(out http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, centerstore.ErrNotFound):
		http.Error(out, "not found", http.StatusNotFound)
	case errors.Is(err, centerstore.ErrConflict), errors.Is(err, centerstore.ErrInvalid):
		http.Error(out, "request denied", http.StatusConflict)
	default:
		http.Error(out, "store unavailable", http.StatusServiceUnavailable)
	}
}

func chatCreateWorkspace(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		var body struct {
			ID string `json:"id"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 2048))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || !chatID.MatchString(body.ID) {
			http.Error(out, "invalid workspace", http.StatusBadRequest)
			return
		}
		ws, err := st.CreateWorkspace(r.Context(), sub, body.ID)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, ws)
	}
}

func chatListWorkspaces(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		list, err := st.ListWorkspaces(r.Context(), sub)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		if list == nil {
			list = []centerstore.Workspace{}
		}
		chatWriteJSON(out, list)
	}
}

func chatCreateAgent(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		wsID := r.PathValue("id")
		var body struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 2048))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || !chatID.MatchString(wsID) || !chatID.MatchString(body.ID) || !chatName.MatchString(body.Name) {
			http.Error(out, "invalid agent", http.StatusBadRequest)
			return
		}
		agent, err := st.CreateAgent(r.Context(), sub, wsID, body.ID, body.Name)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, agent)
	}
}

func chatListAgents(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		wsID := r.PathValue("id")
		if !chatID.MatchString(wsID) {
			http.Error(out, "invalid workspace", http.StatusBadRequest)
			return
		}
		list, err := st.ListAgents(r.Context(), sub, wsID)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		if list == nil {
			list = []centerstore.Agent{}
		}
		chatWriteJSON(out, list)
	}
}

func chatListMessages(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		wsID, aid := r.PathValue("id"), r.PathValue("aid")
		if !chatID.MatchString(wsID) || !chatID.MatchString(aid) {
			http.Error(out, "invalid path", http.StatusBadRequest)
			return
		}
		list, err := st.ListMessages(r.Context(), sub, wsID, aid, 1000)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		if list == nil {
			list = []centerstore.ChatMessage{}
		}
		chatWriteJSON(out, list)
	}
}

func chatListToolCalls(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		ref := centerstore.ChatRef{WorkspaceID: r.PathValue("id"), AgentID: r.PathValue("aid")}
		calls, err := st.ListToolCalls(r.Context(), sub, ref)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, calls)
	}
}

func chatPostMessage(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		wsID, aid := r.PathValue("id"), r.PathValue("aid")
		var body struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || !chatID.MatchString(wsID) || !chatID.MatchString(aid) || strings.TrimSpace(body.Text) == "" || len(body.Text) > 8<<10 || (body.ID != "" && !chatID.MatchString(body.ID)) {
			http.Error(out, "invalid message", http.StatusBadRequest)
			return
		}
		user, err := st.AppendMessage(r.Context(), sub, centerstore.ChatMessage{
			ID: body.ID, WorkspaceID: wsID,
			AgentID: aid,
			Kind:    centerstore.ChatUser,
			Text:    body.Text,
		})
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		out.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(out).Encode(user)
	}
}
