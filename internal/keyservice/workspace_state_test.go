package keyservice

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

type activeWorkers map[string]bool

func (a activeWorkers) Binding(_ context.Context, n centeridentity.Node) (centeridentity.Binding, error) {
	return centeridentity.Binding{Node: n, Enabled: a[n.ID]}, nil
}

// Model Transit with a non-derived KEK so the authenticated payload's
// Workspace binding is tested independently of KDF configuration.
type contextAgnosticTransit struct{ testTransit }

func (w contextAgnosticTransit) Unwrap(_ context.Context, _ string, _ []byte, wrapped []byte) ([]byte, error) {
	r, ok := w.testTransit[string(wrapped)]
	if !ok {
		return nil, ErrDenied
	}
	return bytes.Clone(r.key), nil
}

func TestWorkspaceStateKeysUseCurrentWorkerAssignment(t *testing.T) {
	ctx := t.Context()
	workers := activeWorkers{"worker-one": true, "worker-two": true}
	workspaces := testWorkspaces{"one": {WorkerID: "worker-one"}, "two": {WorkerID: "worker-one"}}
	s := Service{key: "jobs", WorkspaceStateKey: "workspace-state", WorkspaceRegistry: workers,
		workspaces: workspaces, vault: contextAgnosticTransit{testTransit{}}}
	handler, err := s.Routes([]Caller{
		{Identity: Identity{Role: Worker, Node: "worker-one"}, Token: strings.Repeat("1", 32)},
		{Identity: Identity{Role: Worker, Node: "worker-two"}, Token: strings.Repeat("2", 32)},
		{Identity: Identity{Role: Viewer}, Token: strings.Repeat("v", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	first := &Client{server.URL, strings.Repeat("1", 32), server.Client()}
	replacement := &Client{server.URL, strings.Repeat("2", 32), server.Client()}
	viewer := &Client{server.URL, strings.Repeat("v", 32), server.Client()}
	dek, edk, err := first.CreateWorkspaceStateKey(ctx, "one")
	if err != nil || len(dek) != 32 || len(edk) == 0 {
		t.Fatalf("create Workspace key: %v", err)
	}
	opened, err := first.OpenWorkspaceStateKey(ctx, "one", edk)
	if err != nil || !bytes.Equal(dek, opened) {
		t.Fatalf("open Workspace key: %v", err)
	}
	for _, attempt := range []struct {
		client    *Client
		workspace string
	}{
		{first, "two"},
		{replacement, "one"},
		{viewer, "one"},
	} {
		if _, err := attempt.client.OpenWorkspaceStateKey(ctx, attempt.workspace, edk); !errors.Is(err, ErrDenied) {
			t.Fatalf("opened without Workspace authorization or binding: %v", err)
		}
	}
	workers["worker-one"] = false
	if _, err := first.OpenWorkspaceStateKey(ctx, "one", edk); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked Worker opened Workspace state key: %v", err)
	}
	workspaces["one"] = centerprotocol.WorkspaceAccess{WorkerID: "worker-two"}
	opened, err = replacement.OpenWorkspaceStateKey(ctx, "one", edk)
	if err != nil || !bytes.Equal(dek, opened) {
		t.Fatalf("replacement could not use original EDK: %v", err)
	}
}
