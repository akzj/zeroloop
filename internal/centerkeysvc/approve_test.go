package centerkeysvc

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestCenterCannotSwapRecipientOnRetry(t *testing.T) {
	ctx := context.Background()
	var a, b [32]byte
	a[0], b[0] = 1, 2
	svc := New(func(r Request) ([]byte, error) { return append([]byte("wrap:"), r.RecipientPub[:]...), nil })
	req := Request{TicketID: "t1", JobID: "job", NodeID: "node-a", RecipientPub: a, Actor: "node-a", LogsRef: "job-logs"}
	if err := svc.Submit(ctx, req); err != nil {
		t.Fatal(err)
	}
	pending, err := svc.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].TicketID != "t1" || pending[0].LogsRef != "job-logs" {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	rel, err := svc.Approve(ctx, "t1", "human-approver")
	if err != nil || string(rel.WrappedKey) != "wrap:"+string(a[:]) {
		t.Fatalf("approve: %+v %v", rel, err)
	}
	if _, err := svc.RetryRelease(ctx, "t1", b); !errors.Is(err, ErrDenied) {
		t.Fatalf("recipient swap accepted: %v", err)
	}
	again, err := svc.RetryRelease(ctx, "t1", a)
	if err != nil || string(again.WrappedKey) != string(rel.WrappedKey) {
		t.Fatalf("retry: %+v %v", again, err)
	}
	dup := req
	dup.RecipientPub = b
	if err := svc.Submit(ctx, dup); !errors.Is(err, ErrDenied) {
		t.Fatalf("post-release swap submit: %v", err)
	}
	pending, err = svc.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after approve: %+v %v", pending, err)
	}
}

func TestKeysvcPersistPendingAcrossOpen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "keysvc.json")
	wrap := func(r Request) ([]byte, error) { return []byte("wrap:" + r.TicketID), nil }
	svc, err := Open(path, wrap)
	if err != nil {
		t.Fatal(err)
	}
	var pub [32]byte
	pub[0] = 9
	if err := svc.Submit(ctx, Request{
		TicketID: "persist-1", JobID: "job-9", NodeID: "node-a",
		RecipientPub: pub, Actor: "node-a", LogsRef: "job-9-logs",
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path, wrap)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := reopened.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].TicketID != "persist-1" {
		t.Fatalf("reopen pending: %+v %v", pending, err)
	}
	rel, err := reopened.Approve(ctx, "persist-1", "admin")
	if err != nil || string(rel.WrappedKey) != "wrap:persist-1" || rel.LogsRef != "job-9-logs" {
		t.Fatalf("approve after reopen: %+v %v", rel, err)
	}
	again, err := Open(path, wrap)
	if err != nil {
		t.Fatal(err)
	}
	pending, err = again.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after durable approve: %+v %v", pending, err)
	}
	got, err := again.RetryRelease(ctx, "persist-1", pub)
	if err != nil || string(got.WrappedKey) != string(rel.WrappedKey) {
		t.Fatalf("durable retry: %+v %v", got, err)
	}
}
