package centerkeysvc

import (
	"context"
	"errors"
	"testing"
)

func TestCenterCannotSwapRecipientOnRetry(t *testing.T) {
	ctx := context.Background()
	var a, b [32]byte
	a[0], b[0] = 1, 2
	svc := New(func(r Request) ([]byte, error) { return append([]byte("wrap:"), r.RecipientPub[:]...), nil })
	req := Request{TicketID: "t1", JobID: "job", NodeID: "node-a", RecipientPub: a, Actor: "node-a"}
	if err := svc.Submit(ctx, req); err != nil {
		t.Fatal(err)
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
}
