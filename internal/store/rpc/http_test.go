package rpc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/event"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestSeparateClientsShareStoreOverSocket(t *testing.T) {
	dir := socketDir(t)
	store, err := storeimpl.OpenJSON(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "store.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if second, err := Listen(path); err == nil {
		second.Close()
		t.Fatal("a second service took the live socket")
	}
	srv := &http.Server{Handler: Handler(store), ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	defer func() {
		_ = srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	ctx := t.Context()
	a, b := storeclient.NewClient(path), storeclient.NewClient(path)
	defer a.CloseIdleConnections()
	defer b.CloseIdleConnections()
	if _, err := a.RegisterExecutor(ctx, "operator", "node-a", "db"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RegisterExecutor(ctx, "operator", "node-b", "db"); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("same-name write = %v", err)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	bad, err := client.Post("http://store/v1/revoke", "application/json", strings.NewReader(`{"ID":"node-a","Unexpected":true}`))
	if err != nil {
		t.Fatal(err)
	}
	bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad request status = %d", bad.StatusCode)
	}
	centerA := centerschedule.Scheduler{CenterID: "a", Store: a}
	centerB := centerschedule.Scheduler{CenterID: "b", Store: b}
	previous, err := centerA.Attach(ctx, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	if _, err := a.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: "job", ExecutorID: "node-a", ContentRef: "opaque-ref", Authorization: storetest.Grant(t, a, "node-a")})); err != nil {
		t.Fatal(err)
	}
	current, err := centerB.Attach(ctx, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if err := previous.SendNext(ctx, nil, func(centerprotocol.ExecutorFrame) error { t.Error("stale offer"); return nil }); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("old reconciliation = %v", err)
	}
	var offer centerprotocol.ExecutorFrame
	if err := current.SendNext(ctx, nil, func(frame centerprotocol.ExecutorFrame) error { offer = frame; return nil }); err != nil {
		t.Fatal(err)
	}
	if offer.JobID != "job" || offer.ContentRef != "opaque-ref" {
		t.Fatalf("offer = %+v", offer)
	}
	if _, err := current.Acknowledge(ctx, "job", offer.DispatchID); err != nil {
		t.Fatal(err)
	}
	if _, err := current.Finish(ctx, "job", offer.DispatchID, storeprotocol.Result{ExitCode: 7}); err != nil {
		t.Fatal(err)
	}
	if job, err := a.Job(ctx, "job"); err != nil || job.State != storeprotocol.Finished || job.Result.ExitCode != 7 {
		t.Fatalf("result reflected in other client = %+v, %v", job, err)
	}
	if _, err := a.RevokeExecutor(ctx, "operator", "node-a"); err != nil {
		t.Fatal(err)
	}
	if err := current.SendNext(ctx, nil, func(centerprotocol.ExecutorFrame) error { t.Error("revoked offer"); return nil }); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("reconcile after revoke = %v", err)
	}
	if events, err := b.AuditAfter(ctx, 0, 10); err != nil || len(events) != 2 || events[1].Action != storeprotocol.AccessRevoked {
		t.Fatalf("audit = %+v, %v", events, err)
	}
}

func TestListenRequiresPrivateDirectory(t *testing.T) {
	dir := socketDir(t)
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if l, err := Listen(filepath.Join(dir, "no.sock")); err == nil {
		l.Close()
		t.Fatal("started service in non-private directory")
	}
}

func socketDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("development Store uses Unix socket permissions")
	}
	// Some systems limit Unix socket paths to 104 bytes. t.TempDir can exceed it.
	dir, err := os.MkdirTemp("/tmp", "zls-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestStoreContractsOverSocket(t *testing.T) {
	t.Run("chat", func(t *testing.T) { storetest.CheckChat(t, openSocketContract) })
	t.Run("dispatch", func(t *testing.T) { storetest.CheckDispatch(t, openSocketContract) })
}

func openSocketContract(t *testing.T, publisher event.Publisher) func() storetest.ContractStore {
	dir := socketDir(t)
	socket := filepath.Join(dir, "rpc.sock")
	var stop func()
	t.Cleanup(func() {
		if stop != nil {
			stop()
		}
	})
	return func() storetest.ContractStore {
		if stop != nil {
			stop()
			stop = nil
		}
		backend, err := storeimpl.OpenJSONWithEvents(filepath.Join(dir, "store.json"), publisher)
		if err != nil {
			t.Fatal(err)
		}
		listener, err := Listen(socket)
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: Handler(backend), ReadHeaderTimeout: time.Second}
		done := make(chan error, 1)
		go func() { done <- server.Serve(listener) }()
		client := storeclient.NewClient(socket)
		stop = func() {
			client.CloseIdleConnections()
			_ = server.Close()
			if err := <-done; !errors.Is(err, http.ErrServerClosed) {
				t.Error(err)
			}
		}
		return client
	}
}

func TestRuntimeAccountingAndLeaseRoutes(t *testing.T) {
	h := RuntimeHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for _, path := range []string{"/v1/heartbeat", "/v1/budget", "/v1/usage"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
		if w.Code != http.StatusNoContent {
			t.Fatal(path, w.Code)
		}
	}
}
