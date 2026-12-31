package jsonstore

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

func TestLegacyIdleCheckpoint(t *testing.T) {
	var cp checkpoint.Checkpoint
	if err := json.Unmarshal([]byte(`{"state":"waiting","wait_after_delivery":true}`), &cp); err != nil {
		t.Fatal(err)
	}
	if cp.State != checkpoint.Idle || !cp.ParkAfterDelivery {
		t.Fatalf("old checkpoint: %+v", cp)
	}
	data, err := json.Marshal(cp.State)
	if err != nil || string(data) != `"idle"` {
		t.Fatalf("new state %s: %v", data, err)
	}
}

func TestParkAndAppendShareDurableReadiness(t *testing.T) {
	for _, appendFirst := range []bool{false, true} {
		ctx := t.Context()
		d := t.TempDir()
		s, err := Open(d)
		if err != nil {
			t.Fatal(err)
		}
		ref := protocol.AgentRef{WorkspaceID: "ws", AgentID: "agent"}
		if err := s.CreateWorkspace(ctx, ref.WorkspaceID); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateAgent(ctx, ref, checkpoint.Checkpoint{State: checkpoint.Idle}); err != nil {
			t.Fatal(err)
		}
		// A crash between the marker write and the Agent commit leaves a
		// conservative extra hint, which must not wake an idle Agent.
		if err := jsonfile.Write(s.readyPath(ref), ref); err != nil {
			t.Fatal(err)
		}
		s, err = Open(d)
		if err != nil {
			t.Fatal(err)
		}
		if refs, err := s.ListRunnable(ctx, 1); err != nil || len(refs) != 0 {
			t.Fatalf("stale hint: %v %v", refs, err)
		}
		if _, err := os.Stat(s.readyPath(ref)); !os.IsNotExist(err) {
			t.Fatalf("stale marker remains: %v", err)
		}
		rev, err := s.Commit(ctx, ref, 1, checkpoint.Checkpoint{State: checkpoint.Running, HistoryThrough: history.Seq(0)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		appendEvent := func() {
			t.Helper()
			// Replaying the same delivery must retain both its ID and order.
			for range 2 {
				seq, err := s.Append(ctx, ref, protocol.Event{ID: "next", Kind: protocol.UserMessage})
				if err != nil || seq != 1 {
					t.Fatalf("append: %d %v", seq, err)
				}
			}
		}
		if appendFirst {
			appendEvent()
		}
		parked, err := s.Park(ctx, ref, rev)
		if err != nil || parked == appendFirst {
			t.Fatalf("park: %v %v (append first %v)", parked, err, appendFirst)
		}
		if !appendFirst {
			appendEvent()
		}
		s, err = Open(d)
		if err != nil {
			t.Fatal(err)
		}
		refs, err := s.ListRunnable(ctx, 1)
		if err != nil || len(refs) != 1 || refs[0] != ref {
			t.Fatalf("ready after reopen: %v %v", refs, err)
		}
	}
}
