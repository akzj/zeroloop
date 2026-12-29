package center

import (
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func workerUsage(id *centeridentity.Authenticator, st *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "HTTPS required", 400)
			return
		}
		p, err := id.Verify(r.Context(), *r.TLS)
		if err != nil || p.Node().Role != centeridentity.Worker {
			http.Error(w, "not admitted", 403)
			return
		}
		var record sp.UsageRecord
		if servicehttp.Decode(r.Body, 4096, &record) != nil {
			http.Error(w, "invalid record", 400)
			return
		}
		_, err = st.Usage(r.Context(), sp.UsageQuery{Worker: p.Node().ID, Record: &record})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		w.WriteHeader(204)
	}
}
func usageHandler(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatSessionUser(web, w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		out, err := st.Usage(r.Context(), sp.UsageQuery{Owner: owner, ChatRef: sp.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}, From: q.Get("from"), To: q.Get("to")})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		chatWriteJSON(w, out)
	}
}

func workerBudget(id *centeridentity.Authenticator, st *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "HTTPS required", 400)
			return
		}
		p, err := id.Verify(r.Context(), *r.TLS)
		if err != nil || p.Node().Role != centeridentity.Worker {
			http.Error(w, "not admitted", 403)
			return
		}
		var req sp.BudgetRequest
		if servicehttp.Decode(r.Body, 4096, &req) != nil {
			http.Error(w, "invalid budget request", 400)
			return
		}
		out, err := st.Budget(r.Context(), sp.BudgetQuery{Worker: p.Node().ID, BudgetRequest: req})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		chatWriteJSON(w, out)
	}
}

func budgetHandler(web *centeroidc.Web, st *storeclient.Client, origin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatSessionUser(web, w, r)
		if !ok {
			return
		}
		q := sp.BudgetQuery{Owner: owner, BudgetRequest: sp.BudgetRequest{ChatRef: sp.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}}}
		if r.Method == "PUT" {
			if origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "forbidden", 403)
				return
			}
			q.Set = new(sp.Budget)
			if servicehttp.Decode(r.Body, 4096, q.Set) != nil {
				http.Error(w, "invalid budget", 400)
				return
			}
		}
		out, err := st.Budget(r.Context(), q)
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		chatWriteJSON(w, out)
	}
}
