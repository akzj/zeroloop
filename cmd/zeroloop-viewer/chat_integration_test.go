package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/serviceunix"
	"github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/rpc"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent"
	"github.com/akzj/zeroloop/protocol"
)

// Test-only Transit stand-in. Never persist the unwrapped payload.
type testMessageTransit struct{ cipher.AEAD }

func (v testMessageTransit) Wrap(_ context.Context, name string, binding, data []byte) ([]byte, error) {
	return v.Seal(nil, nil, data, append([]byte(name), binding...)), nil
}
func (v testMessageTransit) Unwrap(_ context.Context, name string, binding, data []byte) ([]byte, error) {
	return v.Open(nil, nil, data, append([]byte(name), binding...))
}

func serveChatSocket(t *testing.T, path string, h http.Handler) {
	t.Helper()
	ln, err := serviceunix.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: h}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
}

// Use real Store, Key Service and Worker session boundaries. Only the identity,
// Transit, model and Center relay are fixtures. The relay never receives a DEK.
func TestEncryptedChatRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix sockets")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	root, err := os.MkdirTemp("/tmp", "zl-chat-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.OpenJSON(filepath.Join(root, "db"))
	must(err)
	owner, _ := imageLogin(true).User(nil)
	_, err = db.CreateWorkspace(ctx, owner, "ws")
	must(err)
	_, err = db.CreateAgent(ctx, owner, "ws", "a", "agent")
	must(err)
	for i, id := range []string{"worker", "replacement"} {
		must(db.EnrollNode(ctx, storeprotocol.EnrollNodeRequest{Actor: "fixture", Node: centeridentity.Node{Role: centeridentity.Worker, ID: id}, TLSHash: [32]byte{byte(i + 1)}, WorkerSignKey: bytes.Repeat([]byte{byte(i + 1)}, 32)}))
	}
	ss := filepath.Join(root, "s")
	serveChatSocket(t, ss, rpc.RuntimeHandler(rpc.Handler(db)))
	st := storeclient.NewClient(ss)
	defer st.CloseIdleConnections()
	kek := make([]byte, 32)
	rand.Read(kek)
	b, err := aes.NewCipher(kek)
	must(err)
	aead, err := cipher.NewGCMWithRandomNonce(b)
	must(err)
	ks, err := keyservice.Open(filepath.Join(root, "state"), "jobs", st, nil, testMessageTransit{aead}, st)
	must(err)
	ks.ImageKey = "chat"
	ks.ImageAuthority = st
	ks.WorkspaceRegistry = st
	ks.WorkspaceStateKey = "state"
	callers := []keyservice.Caller{{Identity: keyservice.Identity{Role: keyservice.Viewer}, Token: strings.Repeat("v", 32)}, {Identity: keyservice.Identity{Role: keyservice.Worker, Node: "worker"}, Token: strings.Repeat("w", 32)}, {Identity: keyservice.Identity{Role: keyservice.Worker, Node: "replacement"}, Token: strings.Repeat("n", 32)}}
	routes, err := ks.Routes(callers)
	must(err)
	socket := filepath.Join(root, "k")
	serveChatSocket(t, socket, routes)
	client := func(i int) *keyservice.Client {
		c, e := keyservice.NewClient(socket, callers[i].Token)
		must(e)
		t.Cleanup(c.Close)
		return c
	}
	viewer, worker, next := client(0), client(1), client(2)
	scope := centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}, ID: "msg"}
	const userText = "private-test-question-4711"
	const replyText = "private-test-answer-6733"
	const origin = "https://center.example"
	request, _ := json.Marshal(keyservice.ImageRequest{Scope: scope, Format: centerprotocol.SealedMessageFormat})
	r := httptest.NewRequest("POST", "/v1/image-keys", bytes.NewReader(request))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	viewerHeaders(imageCreate(imageLogin(true), viewer, []string{origin})).ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("issue key: %d", w.Code)
	}
	var grant keyservice.ImageGrant
	must(json.Unmarshal(w.Body.Bytes(), &grant))
	block, err := aes.NewCipher(grant.Key)
	must(err)
	clear(grant.Key)
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	must(err)
	plain, _ := json.Marshal(map[string]string{"text": userText})
	blob := gcm.Seal(nil, nil, plain, scope.AAD(grant.Ref))
	grant.Ref.Digest = centerprotocol.ImageDigest(blob)
	must(os.WriteFile(filepath.Join(root, grant.Ref.Digest), blob, 0600))
	_, err = st.AppendMessage(ctx, owner, storeprotocol.ChatMessage{ID: scope.ID, WorkspaceID: "ws", AgentID: "a", Kind: storeprotocol.ChatUser, Images: &grant.Ref})
	must(err)
	batch, err := st.NextInbox(ctx, storeprotocol.InboxRequest{WorkerID: "worker"})
	must(err)
	if len(batch) != 1 {
		t.Fatal("expected one delivery")
	}
	replies := make(chan string, 2)
	var modelCalls atomic.Int32
	confirmed := make(chan struct{})
	relay := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, e := io.ReadAll(r.Body)
		if e != nil || bytes.Contains(data, []byte(userText)) || bytes.Contains(data, []byte(replyText)) {
			t.Error("plaintext at relay")
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/v1/image-read":
			w.Write(blob)
		case "/v1/agent-tools/history":
			io.WriteString(w, `{}`)
		case "/v1/agent-tools/send_to":
			var reply struct {
				Delivery string                  `json:"delivery_id"`
				Ref      centerprotocol.ImageRef `json:"ref"`
				Sealed   []byte                  `json:"sealed"`
			}
			if json.Unmarshal(data, &reply) != nil || !reply.Ref.Valid() || centerprotocol.ImageDigest(reply.Sealed) != reply.Ref.Digest {
				t.Error("invalid reply")
				w.WriteHeader(400)
				return
			}
			id := centerprotocol.ReplyID("ws", "a", "user", reply.Delivery)
			if e = os.WriteFile(filepath.Join(root, reply.Ref.Digest), reply.Sealed, 0600); e == nil {
				_, e = st.AppendMessage(ctx, owner, storeprotocol.ChatMessage{ID: id, WorkspaceID: "ws", AgentID: "a", Kind: storeprotocol.ChatAssistant, Images: &reply.Ref})
			}
			if e != nil {
				t.Error(e)
				w.WriteHeader(400)
				return
			}
			fmt.Fprintf(w, `{"id":"user","message_id":%q,"status":"delivered"}`, id)
			replies <- id
		default:
			t.Errorf("unexpected relay endpoint %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer relay.Close()
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		n := modelCalls.Add(1)
		name, args := "wait", "{}"
		if n == 2 {
			if !bytes.Contains(data, []byte("delivered")) {
				t.Error("missing delivery receipt")
			}
			close(confirmed)
		}
		if n == 1 {
			if !bytes.Contains(data, []byte(userText)) {
				t.Error("model missing text")
			}
			name = "send_to"
			args = `{"id":"user","message":"` + replyText + `"}`
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[{"type":"function_call","call_id":"turn-%d","name":%q,"arguments":%q}]}`, n, n, name, args)
	}))
	defer model.Close()
	ca := filepath.Join(root, "ca.pem")
	must(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: model.Certificate().Raw}), 0600))
	reader, err := workeragent.NewImageReader(worker, relay.Client(), relay.URL)
	must(err)
	waiting := make(chan struct{}, 1)
	observe := func(event protocol.AgentStateChange) {
		if event.State != protocol.AgentWaiting || event.WorkspaceID != "ws" || event.AgentID != "a" {
			return
		}
		select {
		case <-confirmed:
		default:
			return
		}
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	session, err := workeragent.Open(ctx, workeragent.Config{OnStateChange: observe, Images: reader, ReplyKeys: worker, Provider: "responses", Model: "fixture", BaseURL: model.URL + "/v1", CAFile: ca, Timeout: 4 * time.Second, ToolHTTP: relay.Client(), ToolBaseURL: relay.URL, WorkspaceKeys: worker, StateDir: filepath.Join(root, "runtime")})
	must(err)
	must(session.Post(ctx, batch[0]))
	_, err = db.AcknowledgeInbox(ctx, storeprotocol.InboxReceipt{WorkspaceID: "ws", WorkerID: "worker", Through: batch[0].WorkspaceSeq})
	must(err)
	var replyID string
	select {
	case replyID = <-replies:
	case <-ctx.Done():
		t.Fatal("reply not received")
	}
	select {
	case <-confirmed:
	case <-ctx.Done():
		t.Fatal("no Worker delivery confirmation")
	}
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("agent did not return to waiting after receipt")
	}
	must(session.Close(ctx))
	if modelCalls.Load() != 2 || len(replies) != 0 {
		t.Fatal("unexpected model calls or duplicate reply")
	}
	messages, err := st.ListMessages(ctx, owner, "ws", "a", 10)
	must(err)
	if len(messages) != 2 || messages[0].ID != scope.ID || messages[1].ID != replyID || messages[0].Text != "" || messages[1].Text != "" {
		t.Fatal("unexpected transcript")
	}

	must(db.RevokeNode(ctx, storeprotocol.RevokeNodeRequest{Node: centeridentity.Node{Role: centeridentity.Worker, ID: "worker"}, Actor: "fixture"}))
	_, err = worker.OpenImageKey(ctx, centerpolicy.Subject{}, scope)
	if !errors.Is(err, keyservice.ErrDenied) {
		t.Fatal("revoked worker allowed")
	}
	mux := http.NewServeMux()
	mux.Handle("GET /images/{workspace}/{agent}/{message}", imageHistory(imageLogin(true), viewer, root, origin))
	for id, want := range map[string]string{scope.ID: userText, replyID: replyText} {
		out := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/images/ws/a/"+id+"?format=json", nil)
		req.Header.Set("Origin", origin)
		viewerHeaders(mux).ServeHTTP(out, req)
		var message struct{ Text string }
		if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &message) != nil || message.Text != want {
			t.Fatalf("viewer failed for %s: %d", id, out.Code)
		}
	}
	_, err = db.HandoffWorkspace(ctx, centerprotocol.WorkspaceHandoff{WorkspaceID: "ws", PreviousWorker: "worker", Worker: "replacement", Through: batch[0].WorkspaceSeq})
	must(err)
	opened, err := next.OpenImageKey(ctx, centerpolicy.Subject{}, scope)
	must(err)
	clear(opened.Key)
	must(filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
		if e != nil || !d.Type().IsRegular() {
			return e
		}
		raw, e := os.ReadFile(path)
		if bytes.Contains(raw, []byte(userText)) || bytes.Contains(raw, []byte(replyText)) {
			t.Errorf("plaintext in %s", filepath.Base(path))
		}
		return e
	}))
}
