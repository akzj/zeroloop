package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/akzj/zeroloop/internal/centerkeysvc"
	"github.com/akzj/zeroloop/internal/centeroidc"
)

type keysvcSubmitBody struct {
	TicketID     string `json:"ticket_id"`
	JobID        string `json:"job_id"`
	NodeID       string `json:"node_id"`
	RecipientPub []byte `json:"recipient_pub"`
	Actor        string `json:"actor"`
}

type keysvcApproveBody struct {
	TicketID string `json:"ticket_id"`
}

func adminKeysvcSubmitHandler(web *centeroidc.Web, svc *centerkeysvc.Service) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		out.Header().Set("X-Content-Type-Options", "nosniff")
		if _, err := web.User(r); err != nil {
			http.Error(out, "login required", http.StatusUnauthorized)
			return
		}
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
		dec.DisallowUnknownFields()
		var body keysvcSubmitBody
		if dec.Decode(&body) != nil || body.TicketID == "" || body.JobID == "" || body.NodeID == "" ||
			body.Actor == "" || len(body.RecipientPub) != 32 {
			http.Error(out, "invalid request", http.StatusBadRequest)
			return
		}
		var pub [32]byte
		copy(pub[:], body.RecipientPub)
		err := svc.Submit(r.Context(), centerkeysvc.Request{
			TicketID: body.TicketID, JobID: body.JobID, NodeID: body.NodeID,
			RecipientPub: pub, Actor: body.Actor,
		})
		if err != nil {
			if errors.Is(err, centerkeysvc.ErrDenied) {
				http.Error(out, "denied", http.StatusConflict)
				return
			}
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out.WriteHeader(http.StatusNoContent)
	})
}

func adminKeysvcApproveHandler(web *centeroidc.Web, svc *centerkeysvc.Service) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		out.Header().Set("X-Content-Type-Options", "nosniff")
		sub, err := web.User(r)
		if err != nil {
			http.Error(out, "login required", http.StatusUnauthorized)
			return
		}
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 2048))
		dec.DisallowUnknownFields()
		var body keysvcApproveBody
		if dec.Decode(&body) != nil || body.TicketID == "" {
			http.Error(out, "invalid request", http.StatusBadRequest)
			return
		}
		rel, err := svc.Approve(r.Context(), body.TicketID, sub.ID)
		if err != nil {
			if errors.Is(err, centerkeysvc.ErrDenied) {
				http.Error(out, "denied", http.StatusConflict)
				return
			}
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(rel)
	})
}
