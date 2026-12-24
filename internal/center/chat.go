package center

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

var chatID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)
var chatName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func chatRequireUser(web *centeroidc.Web, out http.ResponseWriter, r *http.Request) (centerpolicy.Subject, bool) {
	sub, ok := chatSessionUser(web, out, r)
	if !ok {
		return sub, false
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(out, "query-free URL required", http.StatusBadRequest)
		return centerpolicy.Subject{}, false
	}
	return sub, true
}

func chatSessionUser(web *centeroidc.Web, out http.ResponseWriter, r *http.Request) (centerpolicy.Subject, bool) {
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	sub, err := web.User(r)
	if err != nil {
		http.Error(out, "login required", http.StatusUnauthorized)
		return centerpolicy.Subject{}, false
	}
	if r.TLS == nil {
		http.Error(out, "HTTPS required", http.StatusBadRequest)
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
	case errors.Is(err, storeprotocol.ErrNotFound):
		http.Error(out, "not found", http.StatusNotFound)
	case errors.Is(err, storeprotocol.ErrConflict), errors.Is(err, storeprotocol.ErrInvalid):
		http.Error(out, "request denied", http.StatusConflict)
	default:
		http.Error(out, "store unavailable", http.StatusServiceUnavailable)
	}
}

func chatCreateWorkspace(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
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

func chatListWorkspaces(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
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
			list = []storeprotocol.Workspace{}
		}
		chatWriteJSON(out, list)
	}
}

func chatCreateAgent(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		wsID := r.PathValue("ws")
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

func chatListAgents(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		wsID := r.PathValue("ws")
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
			list = []storeprotocol.Agent{}
		}
		chatWriteJSON(out, list)
	}
}

func chatListMessages(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatSessionUser(web, out, r)
		if !ok {
			return
		}
		wsID, aid := r.PathValue("ws"), r.PathValue("agent")
		if !chatID.MatchString(wsID) || !chatID.MatchString(aid) {
			http.Error(out, "invalid path", http.StatusBadRequest)
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			params, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(params) != 1 || len(params["after"]) != 1 {
				http.Error(out, "expected one after cursor", http.StatusBadRequest)
				return
			}
			q := storeprotocol.ChatMessageListRequest{Owner: sub, WorkspaceID: wsID, AgentID: aid, Limit: 1000}
			if cursor := params.Get("after"); cursor != "latest" {
				n, err := strconv.Atoi(cursor)
				if err != nil || n < 0 || strconv.Itoa(n) != cursor {
					http.Error(out, "invalid message cursor", http.StatusBadRequest)
					return
				}
				q.After = &n
			}
			page, err := st.MessagePage(r.Context(), q)
			if err != nil {
				chatWriteStoreErr(out, err)
				return
			}
			chatWriteJSON(out, page)
			return
		}
		list, err := st.ListMessages(r.Context(), sub, wsID, aid, 1000)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		if list == nil {
			list = []storeprotocol.ChatMessage{}
		}
		chatWriteJSON(out, list)
	}
}

func chatListToolCalls(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		ref := storeprotocol.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
		calls, err := st.ListToolCalls(r.Context(), sub, ref)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, calls)
	}
}

func chatPostMessage(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		wsID, aid := r.PathValue("ws"), r.PathValue("agent")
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
		user, err := st.AppendMessage(r.Context(), sub, storeprotocol.ChatMessage{
			ID: body.ID, WorkspaceID: wsID,
			AgentID: aid,
			Kind:    storeprotocol.ChatUser,
			Text:    body.Text,
		})
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		slog.Info("chat.accepted", "workspace_id", wsID, "agent_id", aid, "message_id", user.ID)
		out.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(out).Encode(user)
	}
}
