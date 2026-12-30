package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/keyservice"
)

type streamFixture struct{ updates chan string }

func (f streamFixture) ReadPreview(ctx context.Context, user centerpolicy.Subject, ref centerprotocol.ChatRef, cursor keyservice.PreviewCursor) (*keyservice.ReplyPreview, error) {
	if user.ID != "alice" || ref.WorkspaceID != "ws" || ref.AgentID != "agent" {
		return nil, keyservice.ErrDenied
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case text := <-f.updates:
		if text == "" {
			return nil, nil
		}
		if cursor.Attempt != "first" || cursor.Offset > len(text) {
			return nil, keyservice.ErrDenied
		}
		return &keyservice.ReplyPreview{ChatRef: ref, PreviewCursor: cursor, Delta: text[cursor.Offset:]}, nil
	}
}
func TestViewerReplyStream(t *testing.T) {
	const origin = "https://app.example"
	f := streamFixture{make(chan string, 3)}
	mux := http.NewServeMux()
	mux.Handle("GET /{workspace}/{agent}", replyStream(imageLogin(true), f, []string{origin}))
	srv := httptest.NewServer(viewerHeaders(mux))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 4 * time.Second
	req, _ := http.NewRequest("GET", srv.URL+"/ws/agent", nil)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatal(res.StatusCode)
	}
	req.Header.Set("Origin", origin)
	req.URL.RawQuery = "attempt=first&offset=3"
	f.updates <- "你first"
	res, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Access-Control-Allow-Origin") != origin {
		t.Fatal(res.Header)
	}
	scanner := bufio.NewScanner(res.Body)
	for i, want := range []string{"first", " and second", ""} {
		if want != "first" {
			if want == "" {
				f.updates <- ""
			} else {
				f.updates <- "你first" + want
			}
		}
		var frame keyservice.ReplyPreview
		if !scanner.Scan() || json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &frame) != nil || frame.Delta != want || frame.Offset != []int{3, 8, 0}[i] || frame.Clear != (want == "") {
			t.Fatal(scanner.Text(), scanner.Err())
		}
		if !scanner.Scan() || scanner.Text() != "" {
			t.Fatal("missing event delimiter")
		}
	}
}
