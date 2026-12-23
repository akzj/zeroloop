package centerstoreunix

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centerstore"
)

func TestSeparateClientsShareStoreOverSocket(t *testing.T) {
	dir := socketDir(t)
	store, err := centerstore.OpenJSON(filepath.Join(dir, "store.json"))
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
	a, b := NewClient(path), NewClient(path)
	defer a.CloseIdleConnections()
	defer b.CloseIdleConnections()
	if _, err := a.RegisterExecutor(ctx, "operator", "node-a", "db"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RegisterExecutor(ctx, "operator", "node-b", "db"); !errors.Is(err, centerstore.ErrConflict) {
		t.Fatalf("same-name write = %v", err)
	}
	bad, err := b.http.Post("http://store/v1/revoke", "application/json", strings.NewReader(`{"ID":"node-a","Unexpected":true}`))
	if err != nil {
		t.Fatal(err)
	}
	bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad request status = %d", bad.StatusCode)
	}
	centerA := centerschedule.Scheduler{CenterID: "a", Store: a}
	centerB := centerschedule.Scheduler{CenterID: "b", Store: b}
	previous, err := centerA.Attach(ctx, "node-a", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	if _, err := centerA.Submit(ctx, centerstore.JobSpec{ID: "job", ExecutorID: "node-a", ContentRef: "opaque-ref"}); err != nil {
		t.Fatal(err)
	}
	current, err := centerB.Attach(ctx, "node-a", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if _, err := previous.ReconcileOne(ctx); !errors.Is(err, centerstore.ErrFenced) {
		t.Fatalf("old reconciliation = %v", err)
	}
	if found, err := current.ReconcileOne(ctx); !found || err != nil {
		t.Fatalf("reconcile without hint = %t, %v", found, err)
	}
	var offer centerschedule.Offer
	if err := current.WriteNext(ctx, func(x centerschedule.Offer) error { offer = x; return nil }); err != nil {
		t.Fatal(err)
	}
	if offer.JobID != "job" || offer.ContentRef != "opaque-ref" {
		t.Fatalf("offer = %+v", offer)
	}
	if _, err := current.Acknowledge(ctx, "job", offer.DispatchID); err != nil {
		t.Fatal(err)
	}
	if _, err := current.Finish(ctx, "job", offer.DispatchID, centerstore.Result{ExitCode: 7}); err != nil {
		t.Fatal(err)
	}
	if job, err := a.Job(ctx, "job"); err != nil || job.State != centerstore.Finished || job.Result.ExitCode != 7 {
		t.Fatalf("result reflected in other client = %+v, %v", job, err)
	}
	if _, err := a.RevokeExecutor(ctx, "operator", "node-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := current.ReconcileOne(ctx); !errors.Is(err, centerstore.ErrFenced) {
		t.Fatalf("reconcile after revoke = %v", err)
	}
	if events, err := b.AuditAfter(ctx, 0, 10); err != nil || len(events) != 2 || events[1].Action != centerstore.AccessRevoked {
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
