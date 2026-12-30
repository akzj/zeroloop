package keyservice

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

func TestReplyPreviewIsolation(t *testing.T) {
	ctx := t.Context()
	owner := centerpolicy.Subject{Issuer: "issuer", ID: "alice"}
	rec := centerprotocol.ImageAccess{Owner: owner, Worker: "old"}
	auth := &imageFixture{record: rec}
	s := Service{ImageAuthority: auth, WorkspaceRegistry: activeWorkers{"old": true, "next": true}}
	callers := []Caller{{Identity{Worker, "old"}, strings.Repeat("a", 32)}, {Identity{Viewer, ""}, strings.Repeat("b", 32)}, {Identity{Worker, "next"}, strings.Repeat("c", 32)}}
	h, err := s.Routes(callers)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	client := func(i int) *Client { return &Client{srv.URL, callers[i].Token, srv.Client()} }
	worker, viewer, next := client(0), client(1), client(2)
	ref := centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "agent"}
	scope := centerprotocol.ImageScope{ChatRef: ref, ID: "attempt"}
	key := bytes.Repeat([]byte{1}, 32)
	if err := worker.RegisterPreviewKey(ctx, scope, key); err != nil {
		t.Fatal(err)
	}
	if got, err := viewer.ReadPreviewKey(ctx, owner, scope); err != nil || !bytes.Equal(got, key) {
		t.Fatal("key mismatch", err)
	}
	for _, c := range []*Client{next, viewer} {
		if err := c.RegisterPreviewKey(ctx, scope, key); !errors.Is(err, ErrDenied) {
			t.Fatal(err)
		}
	}
	if _, err := worker.ReadPreviewKey(ctx, owner, scope); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, err := viewer.ReadPreviewKey(ctx, centerpolicy.Subject{Issuer: "issuer", ID: "other"}, scope); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if err := worker.RegisterPreviewKey(ctx, scope, make([]byte, 32)); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	rec.Worker = "next"
	auth.set(rec)
	if _, err := viewer.ReadPreviewKey(ctx, owner, scope); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if err := worker.RegisterPreviewKey(ctx, scope, key); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
}
