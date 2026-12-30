package keyservice

import (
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
	p := ReplyPreview{ChatRef: ref, PreviewCursor: PreviewCursor{Attempt: "first"}, Delta: "draft"}
	if _, err := worker.PublishPreview(ctx, p); err != nil {
		t.Fatal(err)
	}
	if v, e := viewer.ReadPreview(ctx, owner, ref, PreviewCursor{}); e != nil || v == nil || *v != p {
		t.Fatal(v, e)
	}
	if _, e := viewer.ReadPreview(ctx, centerpolicy.Subject{Issuer: "issuer", ID: "other"}, ref, PreviewCursor{}); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
	if _, e := worker.ReadPreview(ctx, owner, ref, PreviewCursor{}); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
	for _, c := range []*Client{viewer, next} {
		if _, err := c.PublishPreview(ctx, p); !errors.Is(err, ErrDenied) {
			t.Fatal(err)
		}
	}
	// Empty probes, duplicates and gaps acknowledge the prefix without
	// replaying, truncating or inserting text.
	for _, tc := range []struct {
		offset int
		delta  string
		ack    int
	}{
		{0, "draft", 5}, {15, "gap", 5}, {5, "你", 8}, {5, "你", 8}, {5, "", 8}, {8, "🙂", 12},
	} {
		frame := p
		frame.Offset, frame.Delta = tc.offset, tc.delta
		if n, e := worker.PublishPreview(ctx, frame); e != nil || n != tc.ack {
			t.Fatalf("%+v: %d %v", tc, n, e)
		}
	}
	for _, tc := range []struct {
		cursor PreviewCursor
		start  int
		delta  string
	}{
		{PreviewCursor{"first", 5}, 5, "你🙂"}, {PreviewCursor{"first", 8}, 8, "🙂"}, {PreviewCursor{"first", 12}, 12, ""},
		{PreviewCursor{"first", 6}, 0, "draft你🙂"}, {PreviewCursor{"other", 5}, 0, "draft你🙂"}, {PreviewCursor{"first", 99}, 0, "draft你🙂"},
	} {
		v, e := viewer.ReadPreview(ctx, owner, ref, tc.cursor)
		if e != nil || v == nil || v.Offset != tc.start || v.Delta != tc.delta {
			t.Fatalf("%+v: %+v %v", tc, v, e)
		}
	}
	p.Attempt = "retry"
	if _, err := worker.PublishPreview(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.PublishPreview(ctx, ReplyPreview{ChatRef: ref, PreviewCursor: PreviewCursor{Attempt: "first"}, Clear: true}); err != nil {
		t.Fatal(err)
	}
	if v, e := viewer.ReadPreview(ctx, owner, ref, PreviewCursor{}); e != nil || v == nil || *v != p {
		t.Fatal(v, e)
	}
	rec.Worker = "next"
	auth.set(rec)
	if v, e := viewer.ReadPreview(ctx, owner, ref, PreviewCursor{}); e != nil || v != nil {
		t.Fatal(v, e)
	}
	if _, e := worker.PublishPreview(ctx, p); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
}
