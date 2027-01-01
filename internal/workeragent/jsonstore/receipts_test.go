package jsonstore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/protocol"
)

func TestReceiptSplitPublication(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(dir)
	must(err)
	a := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	must(s.CreateWorkspace(ctx, "w"))
	cp := checkpoint.Checkpoint{State: checkpoint.Idle}
	must(s.CreateAgent(ctx, a, cp))
	// Force two levels of splits in a small fixture.
	var events []protocol.Event
	for i := 0; len(events) < receiptLimit+2; i++ {
		id := fmt.Sprintf("private-%d", i)
		if strings.HasPrefix(eventKey(id), "12") {
			events = append(events, protocol.Event{ID: id, Kind: protocol.UserMessage})
		}
	}
	var messages []protocol.Message
	for _, event := range events[:receiptLimit] {
		seq, err := s.Append(ctx, a, event)
		must(err)
		messages = append(messages, protocol.Message{Kind: event.Kind, EventID: event.ID, EventSeq: seq})
	}
	cp.HistoryThrough = receiptLimit
	cp.ConsumedThrough = receiptLimit
	_, err = s.Commit(ctx, a, 1, cp, messages)
	must(err)
	raw, err := os.ReadFile(s.agentPath(a))
	must(err)
	if bytes.Contains(raw, []byte("private-")) || bytes.Contains(raw, []byte(`"seen"`)) {
		t.Fatal("old receipts in agent")
	}
	t.Logf("consumed=%d agent_file_bytes=%d", receiptLimit, len(raw))
	// A crash after staging all child pages must leave the old root valid.
	r, err := s.read(ctx, a)
	must(err)
	extra := events[receiptLimit]
	fp, err := eventFingerprint(extra)
	must(err)
	must(s.stageReceipts(ctx, a, &r.Receipts, 0, map[string]receipt{eventKey(extra.ID): {Sequence: receiptLimit + 1, Fingerprint: fp}}))
	s, err = Open(dir)
	must(err)
	if err = s.ConfirmEvent(ctx, a, extra); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal("unpublished event visible", err)
	}
	must(s.ConfirmEvent(ctx, a, events[0]))
	seq, err := s.Append(ctx, a, events[receiptLimit+1])
	must(err)
	if seq != receiptLimit+1 {
		t.Fatal(seq)
	}
	seq, err = s.Append(ctx, a, extra)
	must(err)
	if seq != receiptLimit+2 {
		t.Fatal(seq)
	}
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err = OpenEncrypted(ctx, dir, keys, true)
	must(err)
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	for i, e := range events[:receiptLimit] {
		seq, err = s.Append(ctx, a, e)
		must(err)
		if int(seq) != i+1 {
			t.Fatal("lost original event sequence", seq)
		}
	}
	changed := events[0]
	changed.Payload = []byte(`"changed"`)
	if _, err = s.Append(ctx, a, changed); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal("changed event accepted", err)
	}
	r, err = s.read(ctx, a)
	must(err)
	path := s.receiptPath(a, "1", r.Receipts[1])
	raw, err = os.ReadFile(path)
	must(err)
	if bytes.Contains(raw, []byte("children")) {
		t.Fatal("unencrypted index")
	}
	must(os.Remove(path))
	if _, err = s.Append(ctx, a, extra); err == nil {
		t.Fatal("missing page treated as new event")
	}
}

func TestCompletedToolReceiptIsolation(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err := OpenEncrypted(ctx, dir, keys, false)
	must(err)
	a := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	must(s.CreateWorkspace(ctx, "w"))
	cp := checkpoint.Checkpoint{State: checkpoint.Idle}
	must(s.CreateAgent(ctx, a, cp))
	id := "finished"
	call := protocol.Message{Kind: protocol.ToolCall, ToolName: "read_file", CallID: id}
	pending := call
	pending.CallID = "pending"
	cp.ToolCalls = map[string]string{id: "", "pending": ""}
	cp.HistoryThrough = 2
	rev, err := s.Commit(ctx, a, 1, cp, []protocol.Message{call, pending})
	must(err)
	// Both receipts share a prefix, and must publish together.
	event := protocol.Event{Kind: protocol.ToolResult, CallID: id}
	for i := 0; ; i++ {
		event.ID = fmt.Sprintf("result-%d", i)
		if eventKey(event.ID)[0] == callKey(id)[0] {
			break
		}
	}
	_, err = s.Append(ctx, a, event)
	must(err)
	other := event
	other.ID = "another-result"
	if _, err = s.Append(ctx, a, other); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal(err)
	}
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	record, err := s.Load(ctx, a)
	must(err)
	if len(record.Checkpoint.ToolCalls) != 2 {
		t.Fatal("call retired before consumption")
	}
	cp.ToolCalls[id] = event.ID
	cp.ConsumedThrough = 1
	cp.HistoryThrough = 4
	rev, err = s.Commit(ctx, a, rev, cp, []protocol.Message{{Kind: protocol.ToolResult, CallID: id, EventID: event.ID, EventSeq: 1}, {Kind: protocol.AssistantMessage, Payload: []byte(`"done"`)}})
	must(err)
	if cp.ToolCalls[id] != event.ID {
		t.Fatal("mutated caller")
	}
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	record, err = s.Load(ctx, a)
	must(err)
	cp = record.Checkpoint
	if _, ok := cp.ToolCalls["pending"]; !ok || len(cp.ToolCalls) != 1 {
		t.Fatal(cp.ToolCalls)
	}
	seq, err := s.Append(ctx, a, event)
	must(err)
	if seq != 1 {
		t.Fatal(seq)
	}
	if _, err = s.Append(ctx, a, other); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal(err)
	}
	cp.HistoryThrough++
	cp.ToolCalls[id] = ""
	if _, err = s.Commit(ctx, a, rev, cp, []protocol.Message{call}); !errors.Is(err, protocol.ErrModelProtocol) {
		t.Fatal("completed ID reused", err)
	}
	b := protocol.AgentRef{WorkspaceID: "w", AgentID: "b"}
	must(s.Fork(ctx, b, "a", replyID(a, 4)))
	if err = s.ConfirmEvent(ctx, b, event); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal("receipt inherited", err)
	}
	if _, err = s.Append(ctx, b, event); !errors.Is(err, protocol.ErrNotFound) {
		t.Fatal("parent call inherited", err)
	}
}
