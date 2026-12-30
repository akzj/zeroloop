package center

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/centerworker"
)

func testPreviewTransport(t *testing.T, owner *http.Client, worker *centerworker.Client, url string) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	block := centerprotocol.PreviewBlock{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws1", AgentID: "agent"}, PreviewCursor: centerprotocol.PreviewCursor{Attempt: "attempt"}, Sealed: bytes.Repeat([]byte{7}, 31)}
	send := func(want int) {
		t.Helper()
		if n, err := worker.SendPreview(ctx, block); err != nil || n != want {
			t.Fatalf("preview ack %d %v", n, err)
		}
	}
	send(3)
	send(3)
	block.Offset = 3
	block.Sealed = bytes.Repeat([]byte{8}, 32)
	send(7)
	req, _ := http.NewRequestWithContext(ctx, "GET", url+"?attempt=attempt&offset=3", nil)
	res, err := owner.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(res.Status)
	}
	scanner := bufio.NewScanner(res.Body)
	read := func() {
		t.Helper()
		var got centerprotocol.PreviewBlock
		if !scanner.Scan() || json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &got) != nil || got.Clear != block.Clear || !bytes.Equal(got.Sealed, block.Sealed) || !got.Clear && got.Offset != block.Offset {
			t.Fatalf("preview stream %q %v", scanner.Text(), scanner.Err())
		}
		if !scanner.Scan() || scanner.Text() != "" {
			t.Fatal("missing delimiter")
		}
	}
	read()
	block.Offset = 7
	block.Sealed = bytes.Repeat([]byte{9}, 29)
	send(8)
	read()
	block.Clear = true
	block.Sealed = nil
	send(0)
	read()
}

func TestPreviewExpiryAndHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b previewBroker
		owner := centerpolicy.Subject{Issuer: "i", ID: "alice"}
		ref := centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}
		block := centerprotocol.PreviewBlock{ChatRef: ref, PreviewCursor: centerprotocol.PreviewCursor{Attempt: "x"}, Sealed: make([]byte, 31)}
		if n, e := b.append(owner, "w", block); n != 3 || e != nil {
			t.Fatal(n, e)
		}
		block.Offset = 9
		if n, e := b.append(owner, "w", block); n != 3 || e != nil {
			t.Fatal(n, e)
		}
		block.Attempt = "old"
		block.Sealed = nil
		block.Clear = true
		if _, e := b.append(owner, "w", block); e != nil {
			t.Fatal(e)
		}
		cursor := centerprotocol.PreviewCursor{}
		if b.after(owner, "other", ref, cursor) != nil || b.after(centerpolicy.Subject{}, "w", ref, cursor) != nil {
			t.Fatal("scope leak")
		}
		if len(b.after(owner, "w", ref, cursor)) != 1 {
			t.Fatal("stale clear")
		}
		time.Sleep(16 * time.Second)
		synctest.Wait()
		if b.after(owner, "w", ref, cursor) != nil {
			t.Fatal("expired draft")
		}
	})
}
