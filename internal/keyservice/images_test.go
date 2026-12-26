package keyservice

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

type imageFixture struct {
	sync.Mutex
	record centerprotocol.ImageAccess
}

func (f *imageFixture) ImageAccess(context.Context, centerprotocol.ImageScope) (centerprotocol.ImageAccess, error) {
	f.Lock()
	defer f.Unlock()
	return f.record, nil
}
func (f *imageFixture) set(record centerprotocol.ImageAccess) {
	f.Lock()
	defer f.Unlock()
	f.record = record
}
func TestImageKeyAuthorizationAndHandoff(t *testing.T) {
	ctx := t.Context()
	owner := centerpolicy.Subject{Issuer: "issuer", ID: "alice"}
	other := centerpolicy.Subject{Issuer: "issuer", ID: "bob"}
	rec := centerprotocol.ImageAccess{Owner: owner}
	db := &imageFixture{}
	db.set(rec)
	s := Service{key: "jobs", WorkspaceStateKey: "state", ImageKey: "images", ImageAuthority: db, WorkspaceRegistry: activeWorkers{"old": true, "new": true}, vault: contextAgnosticTransit{testTransit{}}}
	calls := []Caller{{Identity{Viewer, ""}, strings.Repeat("v", 32)}, {Identity{Worker, "old"}, strings.Repeat("a", 32)}, {Identity{Worker, "new"}, strings.Repeat("b", 32)}, {Identity{Executor, "exec"}, strings.Repeat("e", 32)}}
	h, err := s.Routes(calls)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	client := func(i int) *Client { return &Client{srv.URL, calls[i].Token, srv.Client()} }
	viewer, old, next, executor := client(0), client(1), client(2), client(3)
	scope := centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "agent"}, ID: "m"}
	req := ImageRequest{Scope: scope, Count: 2, Format: 4}
	deny := func(err error) {
		t.Helper()
		if !errors.Is(err, ErrDenied) {
			t.Fatalf("wanted denial, got %v", err)
		}
	}
	_, err = old.CreateImageKey(ctx, owner, req)
	deny(err)
	_, err = viewer.CreateImageKey(ctx, other, req)
	deny(err)
	g, err := viewer.CreateImageKey(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = viewer.OpenImageKey(ctx, owner, scope)
	deny(err)
	rec.Ref = g.Ref
	rec.Ref.Digest = centerprotocol.ImageDigest([]byte("ciphertext"))
	rec.Exists = true
	rec.Text = req.Text
	rec.Worker = "old"
	db.set(rec)
	_, err = viewer.CreateImageKey(ctx, owner, req)
	deny(err)
	_, err = viewer.OpenImageKey(ctx, other, scope)
	deny(err)
	_, err = executor.OpenImageKey(ctx, owner, scope)
	deny(err)
	_, err = next.OpenImageKey(ctx, owner, scope)
	deny(err)
	check := func(c *Client) {
		t.Helper()
		got, e := c.OpenImageKey(ctx, owner, scope)
		if e != nil || !bytes.Equal(got.Key, g.Key) || got.Ref != rec.Ref {
			t.Fatalf("open: %v", e)
		}
	}
	check(old)
	check(viewer)
	rec.Worker = "new"
	db.set(rec)
	_, err = old.OpenImageKey(ctx, owner, scope)
	deny(err)
	check(next)
	check(viewer)
	rec.Worker = ""
	db.set(rec)
	check(viewer)
	_, err = next.OpenImageKey(ctx, owner, scope)
	deny(err)
	wrong := scope
	wrong.ID = "other"
	_, err = viewer.OpenImageKey(ctx, owner, wrong)
	deny(err)
	rec.Text = "changed"
	db.set(rec)
	_, err = viewer.OpenImageKey(ctx, owner, scope)
	deny(err)
	if ValidImageKey("state", "jobs", "state") || ValidImageKey("jobs", "jobs", "state") {
		t.Fatal("key domains overlap")
	}
}

func TestSealedTextKey(t *testing.T) {
	owner := centerpolicy.Subject{Issuer: "issuer", ID: "alice"}
	rec := centerprotocol.ImageAccess{Owner: owner}
	db := &imageFixture{}
	db.set(rec)
	s := Service{key: "jobs", ImageKey: "messages", ImageAuthority: db, vault: testTransit{}}
	req := ImageRequest{Format: 4, Scope: centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}, ID: "msg"}}
	who := Identity{Role: Viewer}
	g, err := s.imageKey(t.Context(), who, owner, "create-image-key", req)
	if err != nil {
		t.Fatal(err)
	}
	req.Text = "must not appear"
	if _, err = s.imageKey(t.Context(), who, owner, "create-image-key", req); !errors.Is(err, ErrDenied) {
		t.Fatal("accepted public text")
	}
	rec.Ref = g.Ref
	rec.Ref.Digest = centerprotocol.ImageDigest([]byte("blob"))
	rec.Exists = true
	db.set(rec)
	opened, err := s.imageKey(t.Context(), who, owner, "open-image-key", ImageRequest{Scope: req.Scope})
	if err != nil || !bytes.Equal(opened.Key, g.Key) {
		t.Fatalf("text key %v", err)
	}
}

func TestReplyKeyCommittedRetryAndDirection(t *testing.T) {
	ctx := t.Context()
	owner := centerpolicy.Subject{Issuer: "issuer", ID: "alice"}
	record := centerprotocol.ImageAccess{Owner: owner, Worker: "active"}
	db := &imageFixture{}
	db.set(record)
	s := Service{key: "jobs", ImageKey: "chat", ImageAuthority: db, WorkspaceRegistry: activeWorkers{"active": true}, vault: contextAgnosticTransit{testTransit{}}}
	h, err := s.Routes([]Caller{{Identity{Worker, "active"}, strings.Repeat("w", 32)}, {Identity{Viewer, ""}, strings.Repeat("v", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	worker := &Client{server.URL, strings.Repeat("w", 32), server.Client()}
	viewer := &Client{server.URL, strings.Repeat("v", 32), server.Client()}
	scope := centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "agent"}, ID: "reply"}
	if _, err := viewer.CreateReplyKey(ctx, scope); !errors.Is(err, ErrDenied) {
		t.Fatal("viewer issued reply")
	}
	grant, err := worker.CreateReplyKey(ctx, scope)
	if err != nil || grant.Ref.Direction != centerprotocol.ChatAssistant {
		t.Fatal("reply grant", err)
	}
	record.Ref = grant.Ref
	record.Exists = true
	record.Ref.Digest = centerprotocol.ImageDigest([]byte("sealed"))
	db.set(record)
	replay, err := worker.CreateReplyKey(ctx, scope)
	if err != nil || !replay.Committed || len(replay.Key) != 0 {
		t.Fatal("reissued after commit", err)
	}
	opened, err := viewer.OpenImageKey(ctx, owner, scope)
	if err != nil || !bytes.Equal(opened.Key, grant.Key) {
		t.Fatal("owner read", err)
	}
	if _, err := worker.OpenImageKey(ctx, owner, scope); !errors.Is(err, ErrDenied) {
		t.Fatal("worker reopened historical response")
	}
	record.Ref.Direction = centerprotocol.ChatUser
	db.set(record)
	if _, err := viewer.OpenImageKey(ctx, owner, scope); !errors.Is(err, ErrDenied) {
		t.Fatal("message direction changed")
	}
}
