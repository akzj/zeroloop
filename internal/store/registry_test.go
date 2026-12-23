package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func registryContract(t *testing.T, setup func(t *testing.T) storeprotocol.Registry) {
	t.Helper()
	t.Run("concurrent-name", func(t *testing.T) {
		s := setup(t)
		ctx := t.Context()
		const n = 16
		start := make(chan struct{})
		results := make(chan error, n)
		for i := range n {
			go func() {
				<-start
				_, err := s.RegisterExecutor(ctx, "admin", fmt.Sprintf("node-%d", i), "db-readonly")
				results <- err
			}()
		}
		close(start)
		var success int
		for range n {
			if err := <-results; err == nil {
				success++
			} else if !errors.Is(err, storeprotocol.ErrConflict) {
				t.Errorf("register: %v", err)
			}
		}
		if success != 1 {
			t.Fatalf("successes = %d", success)
		}
		node, err := s.ResolveExecutor(ctx, "db-readonly")
		if err != nil || node.State != storeprotocol.Active {
			t.Fatalf("resolved = %+v, %v", node, err)
		}
		events, err := s.AuditAfter(ctx, 0, 10)
		if err != nil || len(events) != 1 || events[0].ExecutorID != node.ID {
			t.Fatalf("audit = %+v, %v", events, err)
		}
	})
	t.Run("identity-lifecycle", func(t *testing.T) {
		s := setup(t)
		ctx := t.Context()
		if _, err := s.RegisterExecutor(ctx, "admin", "old", "db"); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := s.RevokeExecutor(ctx, "admin", "old"); err != nil {
				t.Fatal(err)
			}
		}
		if node, err := s.ResolveExecutor(ctx, "db"); err != nil || node.State != storeprotocol.Revoked {
			t.Fatalf("revoked holder = %+v, %v", node, err)
		}
		if _, err := s.RegisterExecutor(ctx, "admin", "new", "db"); !errors.Is(err, storeprotocol.ErrConflict) {
			t.Fatalf("revocation should retain the name: %v", err)
		}
		for range 2 {
			if _, err := s.DeregisterExecutor(ctx, "admin", "old"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.RegisterExecutor(ctx, "admin", "old", "other"); !errors.Is(err, storeprotocol.ErrConflict) {
			t.Fatalf("old ID cannot be reused: %v", err)
		}
		if _, err := s.RegisterExecutor(ctx, "admin", "new", "db"); err != nil {
			t.Fatal(err)
		}
		if node, err := s.ResolveExecutor(ctx, "db"); err != nil || node.ID != "new" || node.State != storeprotocol.Active {
			t.Fatalf("new holder = %+v, %v", node, err)
		}
		if node, err := s.LookupExecutor(ctx, "old"); err != nil || node.State != storeprotocol.Deregistered {
			t.Fatalf("old identity = %+v, %v", node, err)
		}
		events, err := s.AuditAfter(ctx, 1, 2)
		if err != nil || len(events) != 2 || events[0].Sequence != 2 || events[0].Action != storeprotocol.AccessRevoked || events[1].Sequence != 3 || events[1].Action != storeprotocol.RegistrationGone {
			t.Fatalf("audit page = %+v, %v", events, err)
		}
		last, err := s.AuditAfter(ctx, 3, 10)
		if err != nil || len(last) != 1 || last[0].ExecutorID != "new" {
			t.Fatalf("audit tail = %+v, %v", last, err)
		}
	})
	t.Run("invalid-and-cancelled", func(t *testing.T) {
		s := setup(t)
		ctx := t.Context()
		if _, err := s.RegisterExecutor(ctx, "admin", "exec-1", "Not A Name"); !errors.Is(err, storeprotocol.ErrInvalid) {
			t.Fatalf("invalid name: %v", err)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.RegisterExecutor(cancelled, "admin", "exec-1", "node"); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled register: %v", err)
		}
		if events, err := s.AuditAfter(ctx, 0, 5); err != nil || len(events) != 0 {
			t.Fatalf("audit after rejected writes = %+v, %v", events, err)
		}
	})
}

func TestJSONRegistryContract(t *testing.T) {
	registryContract(t, func(t *testing.T) storeprotocol.Registry {
		return openTestJSON(t, filepath.Join(t.TempDir(), "registry.json"))
	})
}

func TestJSONReopenKeepsStateAndAudit(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "registry.json")
	write := func() []storeprotocol.AuditEvent {
		s := openTestJSON(t, file)
		for _, item := range []struct{ id, name string }{{"node-a", "db"}, {"node-b", "cache"}} {
			if _, err := s.RegisterExecutor(ctx, "admin", item.id, item.name); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.DeregisterExecutor(ctx, "admin", "node-a"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RegisterExecutor(ctx, "admin", "node-c", "db"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RevokeExecutor(ctx, "admin", "node-c"); err != nil {
			t.Fatal(err)
		}
		events, err := s.AuditAfter(ctx, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return events
	}
	before := write()
	s := openTestJSON(t, file)
	if node, err := s.ResolveExecutor(ctx, "db"); err != nil || node.ID != "node-c" || node.State != storeprotocol.Revoked {
		t.Fatalf("reopened node = %+v, %v", node, err)
	}
	if after, err := s.AuditAfter(ctx, 0, 10); err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("reopened audit = %+v, %v; want %+v", after, err, before)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("snapshot mode = %o", info.Mode().Perm())
	}
}

func TestJSONFailedRenameDoesNotPublishState(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "registry.json")
	s := openTestJSON(t, file)
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "admin", "node-a", "db"); !errors.Is(err, storeprotocol.ErrUnavailable) {
		t.Fatalf("write error = %v", err)
	}
	if _, err := s.ResolveExecutor(ctx, "db"); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("failed write should not publish node: %v", err)
	}
	if events, err := s.AuditAfter(ctx, 0, 5); err != nil || len(events) != 0 {
		t.Fatalf("failed write should not publish audit: %+v, %v", events, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "admin", "node-a", "db"); err != nil {
		t.Fatalf("retry after pre-rename failure = %v", err)
	}
}

func TestJSONRejectsCorruptSnapshot(t *testing.T) {
	for _, data := range []string{
		`{"version":1,"executors":`,
		`{"version":1,"executors":{},"audit":[]} false`,
		`{"version":2,"executors":{},"audit":[]}`,
		`{"version":1,"executors":{"a":{"id":"a","name":"db","state":"active"}},"audit":[]}`,
	} {
		file := filepath.Join(t.TempDir(), "registry.json")
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenJSON(file); err == nil {
			t.Errorf("accepted corrupt or inconsistent data: %s", data)
		}
	}
}

func openTestJSON(t *testing.T, file string) *JSON {
	t.Helper()
	s, err := OpenJSON(file)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
