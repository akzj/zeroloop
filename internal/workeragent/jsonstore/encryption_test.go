package jsonstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/protocol"
)

var errKeysOffline = errors.New("keys offline")

type testWorkspaceKeys struct {
	keys            map[string][]byte
	created, opened int
	unavailable     string
}

func (k *testWorkspaceKeys) CreateWorkspaceStateKey(_ context.Context, workspace string) ([]byte, []byte, error) {
	if k.unavailable == workspace {
		return nil, nil, errKeysOffline
	}
	k.created++
	key := make([]byte, 32)
	rand.Read(key)
	k.keys[workspace] = bytes.Clone(key)
	return key, []byte("wrapped-" + workspace), nil
}

func (k *testWorkspaceKeys) OpenWorkspaceStateKey(_ context.Context, workspace string, edk []byte) ([]byte, error) {
	k.opened++
	if k.unavailable == workspace || string(edk) != "wrapped-"+workspace || len(k.keys[workspace]) == 0 {
		return nil, errKeysOffline
	}
	return bytes.Clone(k.keys[workspace]), nil
}

func createPendingAgent(t *testing.T, s *Store, workspace protocol.WorkspaceID) (protocol.AgentRef, protocol.Event) {
	t.Helper()
	ctx := t.Context()
	ref := protocol.AgentRef{WorkspaceID: workspace, AgentID: "private-agent"}
	event := protocol.Event{ID: "first", Kind: protocol.UserMessage, Payload: json.RawMessage(`"private-message"`)}
	if err := s.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAgent(ctx, ref, checkpoint.Checkpoint{State: checkpoint.Waiting}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, ref, event); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteInbox(ctx, string(workspace), map[string]uint64{"private-agent": 1}); err != nil {
		t.Fatal(err)
	}
	return ref, event
}

func TestEncryptedRecordsRecoverAndAuthenticatePath(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	keys := &testWorkspaceKeys{keys: make(map[string][]byte)}
	s, err := OpenEncrypted(ctx, dir, keys, false)
	if err != nil {
		t.Fatal(err)
	}
	first, event := createPendingAgent(t, s, "first")
	second, _ := createPendingAgent(t, s, "second")
	if keys.created != 2 || keys.opened != 0 {
		t.Fatalf("keys created=%d, opened=%d", keys.created, keys.opened)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("plaintext mode opened encrypted state")
	}
	inboxPath := filepath.Join(dir, "inbox", "first.json")
	for _, path := range []string{s.agentPath(first), s.readyPath(first), inboxPath} {
		var sealed sealedRecord
		raw, err := os.ReadFile(path)
		if err != nil || bytes.Contains(raw, []byte("private-")) || json.Unmarshal(raw, &sealed) != nil || len(sealed.Sealed) == 0 {
			t.Fatalf("expected ciphertext in %s: %s, %v", path, raw, err)
		}
	}
	s, err = OpenEncrypted(ctx, dir, keys, false)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := s.ListRunnable(ctx, 2)
	if err != nil || len(ready) != 2 {
		t.Fatalf("ready=%v, err=%v", ready, err)
	}
	if seq, err := s.Append(ctx, first, event); seq != 1 || err != nil {
		t.Fatalf("replayed event: seq=%d, err=%v", seq, err)
	}
	var cursor map[string]uint64
	if err := s.ReadInbox(ctx, "first", &cursor); err != nil || cursor["private-agent"] != 1 {
		t.Fatalf("cursor=%v, err=%v", cursor, err)
	}
	if keys.created != 2 || keys.opened != 2 {
		t.Fatalf("keys created=%d, opened=%d", keys.created, keys.opened)
	}
	raw, err := os.ReadFile(s.agentPath(first))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{s.agentPath(second), inboxPath} {
		if err := os.WriteFile(target, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Load(ctx, second); err == nil {
		t.Fatal("accepted another Workspace's ciphertext")
	}
	if err := s.ReadInbox(ctx, "first", &cursor); err == nil {
		t.Fatal("accepted another file's ciphertext under the same key")
	}
}

func TestPlaintextMigrationResumesAfterKeyServiceFailure(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, event := createPendingAgent(t, s, "alpha")
	second, _ := createPendingAgent(t, s, "beta")
	if fileKey(string(first.WorkspaceID)) > fileKey(string(second.WorkspaceID)) {
		first, second = second, first
	}
	keys := &testWorkspaceKeys{keys: make(map[string][]byte), unavailable: string(second.WorkspaceID)}
	if _, err := OpenEncrypted(ctx, dir, keys, false); err == nil {
		t.Fatal("started encrypted Worker without explicit migration")
	}
	if _, err := OpenEncrypted(ctx, dir, keys, true); !errors.Is(err, errKeysOffline) {
		t.Fatalf("migration should stop on Key Service failure: %v", err)
	}
	var sealed sealedRecord
	if err := jsonfile.Read(s.agentPath(first), &sealed); err != nil || len(sealed.Sealed) == 0 {
		t.Fatalf("first migrated record: %v", err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("plaintext mode opened interrupted migration")
	}
	keys.unavailable = ""
	s, err = OpenEncrypted(ctx, dir, keys, true)
	if err != nil {
		t.Fatal(err)
	}
	if keys.created != 2 {
		t.Fatalf("migration allocated %d DEKs, want 2", keys.created)
	}
	if ready, err := s.ListRunnable(ctx, 2); err != nil || len(ready) != 2 {
		t.Fatalf("ready=%v, err=%v", ready, err)
	}
	if err := s.ConfirmEvent(ctx, first, event); err != nil {
		t.Fatalf("migration lost deduplication receipt: %v", err)
	}
	var cursor map[string]uint64
	if err := s.ReadInbox(ctx, string(second.WorkspaceID), &cursor); err != nil || cursor["private-agent"] != 1 {
		t.Fatalf("migration lost inbox cursor: %v %v", cursor, err)
	}
	if _, err := OpenEncrypted(ctx, dir, keys, false); err != nil {
		t.Fatalf("completed migration still needs flag: %v", err)
	}
}

func TestUsageEncryptedRestart(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err := OpenEncrypted(ctx, dir, keys, false)
	if err != nil {
		t.Fatal(err)
	}
	createPendingAgent(t, s, "ws")
	if err = s.SaveUsage(ctx, "ws", "abc", "private-model"); err != nil {
		t.Fatal(err)
	}
	s, err = OpenEncrypted(ctx, dir, keys, false)
	if err != nil {
		t.Fatal(err)
	}
	files, err := s.UsageFiles()
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || bytes.Contains(raw, []byte("private-model")) {
		t.Fatal("plaintext", err)
	}
	var v string
	if err = s.PendingUsage(ctx, files[0], &v); err != nil || v != "private-model" {
		t.Fatal(v, err)
	}
	if err = s.AckUsage(files[0]); err != nil {
		t.Fatal(err)
	}
}

func TestIntentEncryptedReplay(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err := OpenEncrypted(ctx, dir, keys, false)
	if err != nil {
		t.Fatal(err)
	}
	ref := protocol.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	peer := protocol.AgentRef{WorkspaceID: "ws", AgentID: "b"}
	if err := s.CreateWorkspace(ctx, ref.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []protocol.AgentRef{ref, peer} {
		if err := s.CreateAgent(ctx, id, checkpoint.Checkpoint{State: checkpoint.Waiting}); err != nil {
			t.Fatal(err)
		}
	}
	call := protocol.Message{Kind: protocol.ToolCall, ToolName: "intent_set", CallID: "call", Payload: json.RawMessage(`{"purpose":"private-purpose","intent":"Record goal"}`)}
	d := checkpoint.Delivery{ID: "1", Message: call}
	cp := checkpoint.Checkpoint{State: checkpoint.Running, HistoryThrough: 1, ToolCalls: map[string]string{"call": ""}, Deliveries: []checkpoint.Delivery{d}}
	if _, err := s.Commit(ctx, ref, 1, cp, []protocol.Message{call}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if ok, err := s.ApplyIntent(ctx, ref, d); err != nil || !ok {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(s.agentPath(ref))
		if err != nil || bytes.Contains(raw, []byte("private-purpose")) {
			t.Fatal("plaintext intent", err)
		}
		s, err = OpenEncrypted(ctx, dir, keys, false)
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.load(ctx, ref)
	if err != nil || len(r.Pending) != 1 || len(r.Intents.Nodes) != 1 || r.Intents.Focus != "i1" || !bytes.Contains(r.Pending[0].Payload, []byte("private-purpose")) {
		t.Fatal("lost or replayed intent", err)
	}
	if _, err := s.ApplyIntent(ctx, peer, d); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal(err)
	}
	if notes, err := s.IntentSnapshot(ctx, peer); err != nil || notes != "" {
		t.Fatal(notes, err)
	}
}
