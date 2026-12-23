package center

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/edgeauth"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/rpc"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestCenterReconcilesEnrollmentRoutes(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	authorityPath := filepath.Join(dir, "registry.json")
	authority, err := centerenroll.OpenRegistry(authorityPath)
	if err != nil {
		t.Fatal(err)
	}
	pin := [32]byte{1}
	signKey := ed25519.PublicKey(bytes.Repeat([]byte{2}, ed25519.PublicKeySize))
	token := [32]byte{3}
	workerInvite := storeprotocol.WorkerInvitationSpec{ID: "worker-invite", WorkerID: "worker", TokenHash: token, ExpiresAt: time.Now().Add(time.Minute)}
	if err := authority.CreateWorkerInvite(ctx, "operator", workerInvite); err != nil {
		t.Fatal(err)
	}
	if _, err := authority.RedeemWorkerInvite(ctx, workerInvite.ID, token, pin, signKey); err != nil {
		t.Fatal(err)
	}
	invite := storeprotocol.InvitationSpec{ID: "invite", ExecutorID: "executor", Name: "executor", TokenHash: token, ExpiresAt: time.Now().Add(time.Minute)}
	if err := authority.CreateExecutorInvite(ctx, "operator", invite); err != nil {
		t.Fatal(err)
	}
	if _, err := authority.RedeemExecutorInvite(ctx, invite.ID, token, pin); err != nil {
		t.Fatal(err)
	}

	// Exercise the HTTP contract with a separate Enrollment endpoint.
	enrollPath := filepath.Join(dir, "enroll.sock")
	startEnrollment := func(store centeridentity.NodeRouteSource) *http.Server {
		t.Helper()
		l, err := rpc.Listen(enrollPath)
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.Handle("GET "+edgeauth.NodeRoutesPath, edgeauth.NodeRoutesHandler(store))
		server := &http.Server{Handler: mux}
		t.Cleanup(func() { _ = server.Close(); _ = l.Close() })
		go server.Serve(l)
		return server
	}
	enrollment := startEnrollment(authority)
	source := edgeauth.NewInternalClient(enrollPath)
	defer source.HTTP.CloseIdleConnections()
	storePath := filepath.Join(dir, "store.sock")
	target := storeclient.NewClient(storePath)
	defer target.CloseIdleConnections()
	if err := syncNodeRoutes(ctx, source, target); err == nil {
		t.Fatal("sync succeeded with Center Store offline")
	}

	store, err := storeimpl.OpenJSON(filepath.Join(dir, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := rpc.Listen(storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	server := &http.Server{Handler: rpc.Handler(store)}
	defer server.Close()
	go server.Serve(l)
	if err := syncNodeRoutes(ctx, source, target); err != nil {
		t.Fatal(err)
	}
	if key, err := store.WorkerSignKey(ctx, "worker"); err != nil || !bytes.Equal(key, signKey) {
		t.Fatalf("projected Worker signing key %x: %v", key, err)
	}
	if node, err := store.LookupExecutor(ctx, "executor"); err != nil || node.State != storeprotocol.Active {
		t.Fatalf("projected Executor %+v: %v", node, err)
	}

	// Enrollment persists both revocations even with its HTTP endpoint stopped.
	if err := enrollment.Close(); err != nil {
		t.Fatal(err)
	}
	if err := authority.Revoke(ctx, centeridentity.Node{Role: centeridentity.Worker, ID: "worker"}, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := authority.Revoke(ctx, centeridentity.Node{Role: centeridentity.Executor, ID: "executor"}, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := syncNodeRoutes(ctx, source, target); err == nil {
		t.Fatal("sync succeeded with Enrollment offline")
	}
	if worker, err := store.LookupWorker(ctx, "worker"); err != nil || worker.State != storeprotocol.WorkerActive {
		t.Fatalf("failed read changed projected Worker: %+v: %v", worker, err)
	}
	authority, err = centerenroll.OpenRegistry(authorityPath)
	if err != nil {
		t.Fatal(err)
	}
	startEnrollment(authority)
	for range 2 {
		if err := syncNodeRoutes(ctx, source, target); err != nil {
			t.Fatal(err)
		}
	}
	if worker, err := store.LookupWorker(ctx, "worker"); err != nil || worker.State != storeprotocol.WorkerRevoked {
		t.Fatalf("projected Worker %+v: %v", worker, err)
	}
	if node, err := store.LookupExecutor(ctx, "executor"); err != nil || node.State != storeprotocol.Revoked {
		t.Fatalf("projected Executor %+v: %v", node, err)
	}
	if err := target.ApplyNodeRoutes(ctx, centeridentity.RouteSnapshot{Revision: 0, Nodes: []centeridentity.NodeRoute{}}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("stale route snapshot should be fenced: %v", err)
	}
	snapshot, err := source.NodeRoutes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Nodes = snapshot.Nodes[:1]
	if err := target.ApplyNodeRoutes(ctx, snapshot); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("different contents at the same revision: %v", err)
	}
	snapshot.Revision++
	if err := target.ApplyNodeRoutes(ctx, snapshot); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("snapshot omitted a previously projected node: %v", err)
	}
	if _, err := target.DeregisterExecutor(ctx, "operator", "executor"); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("local call mutated an Enrollment route: %v", err)
	}

}
