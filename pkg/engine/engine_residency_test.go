package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
)

type residencyModel func(context.Context, ModelInput) (ModelOutput, error)

func (f residencyModel) Generate(ctx context.Context, in ModelInput) (ModelOutput, error) {
	return f(ctx, in)
}

type discardDelivery struct{}

func (discardDelivery) Handle(context.Context, AgentRef, Delivery) error { return nil }

func TestIdleAgentsHaveNoResidentRunRecord(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	st, err := jsonstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateWorkspace(ctx, "ws"); err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		ref := AgentRef{WorkspaceID: "ws", AgentID: AgentID(fmt.Sprint(i))}
		if err := st.CreateAgent(ctx, ref, Checkpoint{State: Waiting}); err != nil {
			t.Fatal(err)
		}
	}
	entered := make(chan AgentRef, 3)
	unblock := make(chan struct{})
	model := residencyModel(func(ctx context.Context, in ModelInput) (ModelOutput, error) {
		entered <- in.Agent
		select {
		case <-unblock:
		case <-ctx.Done():
			return ModelOutput{}, ctx.Err()
		}
		return ModelOutput{Messages: []Message{{Kind: Wait}}}, nil
	})
	eng, err := New(ctx, Options{Store: st, Model: model, Handler: discardDelivery{}, MaxActive: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close(ctx)
	e := eng.(*engine)
	check := func(active, resident int) bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.active == active && len(e.agents) == resident
	}
	if !check(0, 0) {
		t.Fatal("idle records were loaded")
	}
	idle := AgentRef{WorkspaceID: "ws", AgentID: "199"}
	if _, err := eng.Status(ctx, idle); err != nil || !check(0, 0) {
		t.Fatalf("status loaded a resident Agent: %v", err)
	}
	for _, id := range []AgentID{"1", "2", "3"} {
		if _, err := eng.Post(ctx, AgentRef{WorkspaceID: "ws", AgentID: id}, Event{ID: "message", Kind: UserMessage}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("two independent Agents did not start")
		}
	}
	if !check(2, 2) {
		t.Fatal("execution limit did not bound resident records")
	}
	close(unblock)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("queued Agent did not start")
	}
	for !check(0, 0) {
		select {
		case <-ctx.Done():
			t.Fatal("wait did not release records")
		case <-time.After(time.Millisecond):
		}
	}
}
