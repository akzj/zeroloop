package webui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/apphost"
	"github.com/coder/websocket"
)

func TestWorkerWebUIRejectsNonlocalAccess(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("requires OpenSSH client")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(config, []byte("provider: chat\nchat:\n  model: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app, err := apphost.Open(ctx, apphost.Options{Dir: dir, ConfigPath: config, WorkerTarget: "fixture", WorkerTasks: []string{"check"}})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(context.Background())
	nonlocal := New(app, Options{Addr: "0.0.0.0:0"})
	if err := nonlocal.ListenAndServe(ctx); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("nonloopback listener: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(New(app, Options{}).serveWS))
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http")
	for _, opt := range []*websocket.DialOptions{
		{HTTPHeader: http.Header{"Origin": []string{"https://fixture.invalid"}}},
		{Host: "fixture.invalid"},
	} {
		conn, res, err := websocket.Dial(ctx, url, opt)
		if conn != nil {
			conn.CloseNow()
		}
		if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
			t.Fatalf("nonlocal websocket was not rejected: %v, %v", res, err)
		}
	}
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{server.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	conn.CloseNow()
}
