package center

import (
	"encoding/json"
	"errors"
	"io"

	"net/http"
	"net/url"
	"regexp"
	"strconv"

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

func chatCreateAgent(web *centeroidc.Web, st *storeclient.Client, vault *profileVault) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		wsID := r.PathValue("ws")
		var body struct {
			ChildProfile   string                     `json:"child_profile_id"`
			ShareExecutors bool                       `json:"share_executors"`
			Branch         *storeprotocol.BranchPoint `json:"branch,omitempty"`
			ProfileID      string                     `json:"llm_profile_id"`
			ID             string                     `json:"id"`
			Name           string                     `json:"name"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 2048))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || (vault != nil) != (body.ProfileID != "") || !chatID.MatchString(wsID) || (body.ID != "" && !chatID.MatchString(body.ID)) || !chatName.MatchString(body.Name) {
			http.Error(out, "invalid agent", http.StatusBadRequest)
			return
		}
		if vault != nil {
			profiles, err := st.Profiles(r.Context(), storeprotocol.ProfileQuery{Owner: sub})
			if err != nil {
				chatWriteStoreErr(out, err)
				return
			}
			if !vault.childAvailable(profiles.Profiles, body.ChildProfile) {
				http.Error(out, "Invalid child profile", 400)
				return
			}
			available := false
			for _, p := range profiles.Profiles {
				if p.ID == body.ProfileID && vault.endpoint(p) != "" {
					available = true
					break
				}
			}
			if !available {
				http.Error(out, "LLM profile unavailable", 404)
				return
			}
		}
		agent, err := st.CreateAgentWithProfile(r.Context(), storeprotocol.ChatAgentCreateRequest{ChildProfile: body.ChildProfile, ShareExecutors: body.ShareExecutors, Owner: sub, WorkspaceID: wsID, AgentID: body.ID, Name: body.Name, ProfileID: body.ProfileID, Branch: body.Branch})
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, agent)
	}
}

func chatListAgents(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatSessionUser(web, out, r)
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
		q, err := url.ParseQuery(r.URL.RawQuery)
		mode := q.Get("lifecycle")
		if err != nil || len(q) > 0 && (len(q) != 1 || len(q["lifecycle"]) != 1 || mode != "active" && mode != "archived" && mode != "all") {
			http.Error(out, "invalid lifecycle", 400)
			return
		}
		if mode != "all" {
			filtered := list[:0]
			for _, a := range list {
				if (a.Lifecycle != storeprotocol.ActiveAgent) == (mode == "archived") {
					filtered = append(filtered, a)
				}
			}
			list = filtered
		}
		type entry struct {
			storeprotocol.Agent
			Skill *systemSkill `json:"system_skill,omitempty"`
		}
		result := make([]entry, 0, len(list))
		for _, a := range list {
			item := entry{Agent: a}
			if a.Lifecycle == storeprotocol.ActiveAgent {
				item.Skill = skillFor(a)
			}
			result = append(result, item)
		}
		chatWriteJSON(out, result)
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
			if err != nil || len(params) != 1 || (len(params["after"]) != 1 && len(params["before"]) != 1 && len(params["at"]) != 1) {
				http.Error(out, "expected one message cursor", http.StatusBadRequest)
				return
			}
			q := storeprotocol.ChatMessageListRequest{Owner: sub, WorkspaceID: wsID, AgentID: aid, Limit: 1000}
			cursor := params.Get("after")
			if params.Has("before") {
				cursor = params.Get("before")
			}
			if params.Has("at") {
				q.Anchor = params.Get("at")
				q.Limit = 100
				if !chatID.MatchString(q.Anchor) {
					http.Error(out, "invalid message anchor", http.StatusBadRequest)
					return
				}
			} else if cursor != "latest" || params.Has("before") {
				n, err := strconv.Atoi(cursor)
				if err != nil || n < 0 || strconv.Itoa(n) != cursor {
					http.Error(out, "invalid message cursor", http.StatusBadRequest)
					return
				}
				if params.Has("before") {
					q.Before = &n
					q.Limit = 100
				} else {
					q.After = &n
				}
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
