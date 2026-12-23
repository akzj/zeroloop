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

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
	"github.com/akzj/zeroloop/internal/edgeauth"
)

func TestCenterReconcilesEnrollmentRoutes(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	authorityPath := filepath.Join(dir, "nodes.json")
	authority, err := centerstore.OpenJSON(authorityPath)
	if err != nil {
		t.Fatal(err)
	}
	pin := [32]byte{1}
	if _, err := authority.RegisterWorker(ctx, "worker", pin); err != nil {
		t.Fatal(err)
	}
	signKey := ed25519.PublicKey(bytes.Repeat([]byte{2}, ed25519.PublicKeySize))
	if err := authority.BindWorkerSignKey(ctx, "worker", signKey); err != nil {
		t.Fatal(err)
	}
	token := [32]byte{3}
	invite := centerstore.InvitationSpec{ID: "invite", ExecutorID: "executor", Name: "executor", TokenHash: token, ExpiresAt: time.Now().Add(time.Minute)}
	if err := authority.CreateExecutorInvite(ctx, "operator", invite); err != nil {
		t.Fatal(err)
	}
	if _, err := authority.RedeemExecutorInvite(ctx, invite.ID, token, pin); err != nil {
		t.Fatal(err)
	}

	// Exercise the HTTP contract with a separate Enrollment endpoint.
	enrollPath := filepath.Join(dir, "enroll.sock")
	startEnrollment := func(store *centerstore.JSON) *http.Server {
		t.Helper()
		l, err := centerstoreunix.Listen(enrollPath)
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
	target := centerstoreunix.NewClient(storePath)
	defer target.CloseIdleConnections()
	if err := syncNodeRoutes(ctx, source, target); err == nil {
		t.Fatal("sync succeeded with Center Store offline")
	}

	store, err := centerstore.OpenJSON(filepath.Join(dir, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := centerstoreunix.Listen(storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	server := &http.Server{Handler: centerstoreunix.Handler(store)}
	defer server.Close()
	go server.Serve(l)
	if err := syncNodeRoutes(ctx, source, target); err != nil {
		t.Fatal(err)
	}
	if key, err := store.WorkerSignKey(ctx, "worker"); err != nil || !bytes.Equal(key, signKey) {
		t.Fatalf("projected Worker signing key %x: %v", key, err)
	}
	if node, err := store.LookupExecutor(ctx, "executor"); err != nil || node.State != centerstore.Active {
		t.Fatalf("projected Executor %+v: %v", node, err)
	}

	// Enrollment persists both revocations even with its HTTP endpoint stopped.
	if err := enrollment.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := authority.RevokeWorker(ctx, "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := authority.RevokeExecutor(ctx, "operator", "executor"); err != nil {
		t.Fatal(err)
	}
	if err := syncNodeRoutes(ctx, source, target); err == nil {
		t.Fatal("sync succeeded with Enrollment offline")
	}
	if worker, err := store.LookupWorker(ctx, "worker"); err != nil || worker.State != centerstore.WorkerActive {
		t.Fatalf("failed read changed projected Worker: %+v: %v", worker, err)
	}
	authority, err = centerstore.OpenJSON(authorityPath)
	if err != nil {
		t.Fatal(err)
	}
	startEnrollment(authority)
	for range 2 {
		if err := syncNodeRoutes(ctx, source, target); err != nil {
			t.Fatal(err)
		}
	}
	if worker, err := store.LookupWorker(ctx, "worker"); err != nil || worker.State != centerstore.WorkerRevoked {
		t.Fatalf("projected Worker %+v: %v", worker, err)
	}
	if node, err := store.LookupExecutor(ctx, "executor"); err != nil || node.State != centerstore.Revoked {
		t.Fatalf("projected Executor %+v: %v", node, err)
	}
	if err := syncNodeRoute(ctx, target, centeridentity.NodeRoute{
		Role: centeridentity.Executor, ID: "executor", State: centeridentity.RouteActive, ExecutorName: "executor",
	}); !errors.Is(err, centerstore.ErrConflict) {
		t.Fatalf("stale active state should not reopen revoked route: %v", err)
	}
}
