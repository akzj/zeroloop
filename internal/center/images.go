package center

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Private archive outside all web roots. Only the worker listener serves blobs.
func imageDir() string { return os.Getenv("ZEROLOOP_IMAGE_ARCHIVE") }

// Link publishes only complete, synced bytes and never replaces an existing object.
func archiveImage(dir string, data []byte) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", os.ErrInvalid
	}
	digest := centerprotocol.ImageDigest(data)
	f, err := os.CreateTemp(dir, ".incoming-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	dest := filepath.Join(dir, digest)
	if err = os.Link(f.Name(), dest); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		existing, err := os.ReadFile(dest)
		if err != nil || centerprotocol.ImageDigest(existing) != digest {
			return "", os.ErrInvalid
		}
	}
	d, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer d.Close()
	return digest, d.Sync()
}

func imageUpload(web *centeroidc.Web, st *storeclient.Client, origin, viewer string, configOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		ws, agent := r.PathValue("ws"), r.PathValue("agent")
		if !chatID.MatchString(ws) || !chatID.MatchString(agent) {
			http.NotFound(w, r)
			return
		}
		if !filepath.IsAbs(imageDir()) || viewer == "" {
			http.Error(w, "Image input is disabled.", 503)
			return
		}
		agents, err := st.ListAgents(r.Context(), user, ws)
		if err != nil || !slices.ContainsFunc(agents, func(a storeprotocol.Agent) bool { return a.ID == agent }) {
			http.NotFound(w, r)
			return
		}
		if configOnly {
			chatWriteJSON(w, map[string]string{"viewer": viewer})
			return
		}
		if slices.ContainsFunc(agents, func(a storeprotocol.Agent) bool { return a.ID == agent && a.Lifecycle != storeprotocol.ActiveAgent }) {
			http.Error(w, "Agent is read-only", 409)
			return
		}
		if origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "invalid image request", 403)
			return
		}
		var body struct {
			ID     string                  `json:"id"`
			Text   string                  `json:"text"`
			Ref    centerprotocol.ImageRef `json:"ref"`
			Sealed []byte                  `json:"sealed"`
		}
		if servicehttp.Decode(r.Body, centerprotocol.MaxMessageRequest, &body) != nil || !chatID.MatchString(body.ID) || len(body.Sealed) > centerprotocol.MaxImageBundle || len(body.Sealed) <= centerprotocol.ImageNonceBytes+16 || strings.TrimSpace(body.Text) != body.Text {
			http.Error(w, "invalid image message", 400)
			return
		}
		body.Ref.Digest = centerprotocol.ImageDigest(body.Sealed)
		if body.Ref.Direction != centerprotocol.ChatUser || !body.Ref.Valid() || !centerprotocol.ValidContent(body.Ref.Format, body.Ref.Count, body.Text) {
			http.Error(w, "invalid image metadata", 400)
			return
		}
		_, err = archiveImage(imageDir(), body.Sealed)
		if err != nil {
			http.Error(w, "image archive unavailable", 503)
			return
		}
		msg, err := st.AppendMessage(r.Context(), user, storeprotocol.ChatMessage{WorkspaceID: ws, AgentID: agent, ID: body.ID, Kind: storeprotocol.ChatUser, Text: body.Text, Images: &body.Ref})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(202)
		chatWriteJSON(w, msg)
	}
}

func imageRead(identity *centeridentity.Authenticator, st *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.URL.RawQuery != "" || !filepath.IsAbs(imageDir()) {
			http.NotFound(w, r)
			return
		}
		principal, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil {
			http.Error(w, "node not admitted", 403)
			return
		}
		var req struct {
			centerprotocol.ChatRef
			ID     string                  `json:"id"`
			Images centerprotocol.ImageRef `json:"images"`
		}
		if servicehttp.Decode(r.Body, 4096, &req) != nil || !req.Images.Valid() || !chatID.MatchString(req.ID) {
			http.NotFound(w, r)
			return
		}
		_, err = st.ResolveAgentScope(r.Context(), storeprotocol.ChatOrigin{ChatRef: req.ChatRef, EventID: req.ID, WorkerID: principal.Node().ID, ImageDigest: req.Images.Digest})
		if err != nil {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(filepath.Join(imageDir(), req.Images.Digest))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.Copy(w, io.LimitReader(f, centerprotocol.MaxImageBundle+1))
	}
}
