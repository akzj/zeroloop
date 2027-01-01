// Package jsonstore persists one checkpoint, mailbox and history per Agent.
// A Store has one owning Engine process. No idle Agent is held in memory.
package jsonstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/internal/workeragent/intent"
	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

type Store struct {
	root  string
	mu    sync.Mutex
	state *encryptedState
}

// Version 6 pages the context timeline and separates model continuation state.
const recordVersion = 6

type record struct {
	Model             *modelRef         `json:"model,omitempty"`
	SnapshotPages     []snapshotPage    `json:"snapshot_pages,omitempty"`
	Pages             []pageRef         `json:"pages,omitempty"`
	ExchangeSlot      int               `json:"exchange_slot,omitempty"`
	Format            int               `json:"format"`
	UsageTail         []usagePoint      `json:"usage_tail,omitempty"`
	Segments          []segment         `json:"segments,omitempty"`
	Snapshots         []snapshotRef     `json:"snapshots,omitempty"`
	BranchUnavailable bool              `json:"branch_unavailable,omitempty"`
	Intents           intent.State      `json:"intents,omitzero"`
	Ref               protocol.AgentRef `json:"ref"`
	checkpoint.AgentRecord
	History      []history.Entry        `json:"history,omitempty"`
	LastSequence protocol.EventSeq      `json:"last_sequence"`
	Pending      []protocol.QueuedEvent `json:"pending,omitempty"`
	Receipts     receiptRoot            `json:"receipts"`
}

type receipt struct {
	Sequence    protocol.EventSeq `json:"sequence"`
	Fingerprint string            `json:"fingerprint"`
}

var _ checkpoint.Store = (*Store)(nil)

func Open(root string) (*Store, error) {
	return open(context.Background(), root, nil, false)
}

// OpenEncrypted opens Worker state with Workspace keys, optionally converting legacy files.
func OpenEncrypted(ctx context.Context, root string, keys WorkspaceKeys, migrate bool) (*Store, error) {
	if keys == nil {
		return nil, errors.New("Workspace state key service is required")
	}
	return open(ctx, root, keys, migrate)
}

func open(ctx context.Context, root string, keys WorkspaceKeys, migrate bool) (*Store, error) {
	if root == "" {
		return nil, protocol.ErrInvalid
	}
	path, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	for _, name := range []string{"workspaces", "ready", "inbox", "usage"} {
		if err := jsonfile.MakeDir(filepath.Join(path, name)); err != nil {
			return nil, err
		}
	}
	st := &Store{root: path}
	if err := st.openState(ctx, keys, migrate); err != nil {
		return nil, err
	}
	return st, nil
}

func fileKey(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (s *Store) workspace(id protocol.WorkspaceID) string {
	return filepath.Join(s.root, "workspaces", fileKey(string(id)))
}

func (s *Store) agentPath(ref protocol.AgentRef) string {
	return filepath.Join(s.workspace(ref.WorkspaceID), fileKey(string(ref.AgentID))+".json")
}

func (s *Store) readyPath(ref protocol.AgentRef) string {
	key := fileKey(string(ref.WorkspaceID)) + fileKey(string(ref.AgentID))
	return filepath.Join(s.root, "ready", key+".json")
}

func (s *Store) CreateWorkspace(ctx context.Context, id protocol.WorkspaceID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	path := s.workspace(id)
	err := os.Mkdir(path, 0700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if syncErr := jsonfile.SyncDir(filepath.Dir(path)); syncErr != nil {
		return syncErr
	}
	if s.state != nil {
		if _, keyErr := s.state.key(ctx, fileKey(string(id)), string(id), createEmptyKey); keyErr != nil {
			return keyErr
		}
	}
	if err != nil {
		return protocol.ErrExists
	}
	return nil
}

func (s *Store) CreateAgent(ctx context.Context, ref protocol.AgentRef, initial checkpoint.Checkpoint) error {
	return s.createAgent(ctx, ref, initial, false)
}

// A missing parent must not block the workspace inbox or silently start a blank chat.
func (s *Store) CreateUnavailableBranch(ctx context.Context, ref protocol.AgentRef) error {
	return s.createAgent(ctx, ref, checkpoint.Checkpoint{State: checkpoint.Idle}, true)
}

func (s *Store) createAgent(ctx context.Context, ref protocol.AgentRef, initial checkpoint.Checkpoint, unavailable bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if (initial.State != checkpoint.Idle && initial.State != checkpoint.Stopped) || initial.HistoryThrough != 0 || initial.ConsumedThrough != 0 ||
		initial.ResumeRequested || initial.Failure != "" || len(initial.Deliveries) != 0 {
		return protocol.ErrInvalid
	}
	if _, err := os.Stat(s.workspace(ref.WorkspaceID)); err != nil {
		return storeError(err)
	}
	path := s.agentPath(ref)
	if _, err := os.Stat(path); err == nil {
		return protocol.ErrExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	r := &record{Format: recordVersion, Ref: ref, BranchUnavailable: unavailable, AgentRecord: checkpoint.AgentRecord{Revision: 1, Checkpoint: initial}}
	if err := s.stageModel(ctx, r); err != nil {
		return err
	}
	return s.write(ctx, string(ref.WorkspaceID), path, r)
}

func storeError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return protocol.ErrNotFound
	}
	return err
}

func (s *Store) read(ctx context.Context, ref protocol.AgentRef) (*record, error) {
	var r record
	if err := s.readFile(ctx, string(ref.WorkspaceID), s.agentPath(ref), &r); err != nil {
		return nil, storeError(err)
	}
	if r.Format != recordVersion {
		return nil, fmt.Errorf("unsupported agent history format %d: %w", r.Format, protocol.ErrInvalid)
	}
	if (r.Receipts == (receiptRoot{})) != (r.LastSequence == 0) {
		return nil, protocol.ErrInvalid
	}
	for _, slot := range r.Receipts {
		if slot > 2 {
			return nil, protocol.ErrInvalid
		}
	}
	if len(r.Checkpoint.ModelState) > 0 || (r.Model != nil && (r.Model.Slot < 1 || r.Model.Slot > 2 || r.Model.Revision == 0 || r.Model.Revision > r.Revision)) {
		return nil, protocol.ErrInvalid
	}
	var last history.Seq
	for _, p := range r.Pages {
		if p.Through <= last || p.Through-last < pageSize || p.Through-last > pageSize*64 {
			return nil, protocol.ErrInvalid
		}
		last = p.Through
	}
	if len(r.Segments) >= pageSize || !validSegments(r.Segments, last) {
		return nil, protocol.ErrInvalid
	}
	if !r.validTimeline() || r.ExchangeSlot < 0 || r.ExchangeSlot > 2 {
		return nil, protocol.ErrInvalid
	}
	if r.Ref != ref || r.Revision == 0 || r.Checkpoint.ConsumedThrough > r.LastSequence ||
		r.Checkpoint.HistoryThrough != r.sealedThrough()+history.Seq(len(r.History)) || r.Checkpoint.LastModelInputThrough > r.Checkpoint.HistoryThrough ||
		protocol.EventSeq(len(r.Pending)) != r.LastSequence-r.Checkpoint.ConsumedThrough {
		return nil, fmt.Errorf("invalid record for %v", ref)
	}
	return &r, nil
}

func (s *Store) load(ctx context.Context, ref protocol.AgentRef) (*record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.read(ctx, ref)
}

// ContextUsage reads only the usage fields from a saved checkpoint.
func (s *Store) ContextUsage(ctx context.Context, ref protocol.AgentRef) (*modelcontext.Usage, error) {
	u, _, err := s.contextInfo(ctx, ref, false)
	return u, err
}

func (s *Store) ContextInfo(ctx context.Context, ref protocol.AgentRef) (*modelcontext.Usage, []protocol.ContextBoundary, error) {
	return s.contextInfo(ctx, ref, true)
}

func (s *Store) contextInfo(ctx context.Context, ref protocol.AgentRef, includeTimeline bool) (*modelcontext.Usage, []protocol.ContextBoundary, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var record struct {
		SnapshotPages []snapshotPage    `json:"snapshot_pages"`
		Format        int               `json:"format"`
		Snapshots     []snapshotRef     `json:"snapshots"`
		Ref           protocol.AgentRef `json:"ref"`
		Checkpoint    struct {
			ContextUsage *modelcontext.Usage `json:"context_usage"`
		} `json:"checkpoint"`
	}
	if err := s.readFile(ctx, string(ref.WorkspaceID), s.agentPath(ref), &record); err != nil {
		return nil, nil, err
	}
	if record.Format != recordVersion {
		return nil, nil, protocol.ErrInvalid
	}
	if record.Ref != ref {
		return nil, nil, protocol.ErrConflict
	}
	if !includeTimeline {
		return record.Checkpoint.ContextUsage, nil, nil
	}
	var intervals []protocol.ContextBoundary
	add := func(refs []snapshotRef) {
		for _, snap := range refs {
			if snap.Derived || snap.Through == 0 {
				continue
			}
			item := protocol.ContextBoundary{Through: uint64(snap.Through), Reply: snap.Anchor}
			if n := len(intervals); n > 0 && intervals[n-1].Through == item.Through {
				intervals[n-1] = item
			} else {
				intervals = append(intervals, item)
			}
		}
	}
	for i := range record.SnapshotPages {
		refs, err := s.snapshotPage(ctx, ref.WorkspaceID, record.SnapshotPages, i)
		if err != nil {
			return nil, nil, err
		}
		add(refs)
	}
	add(record.Snapshots)
	return record.Checkpoint.ContextUsage, intervals, nil
}

func runnable(r *record) bool {
	cp := r.Checkpoint
	if cp.ArchiveFence {
		return false
	}
	return (cp.State == checkpoint.Stopped && cp.StopReason != "" && !cp.RetryAfter.IsZero()) || cp.FailureNoticeID != "" || cp.State == checkpoint.Running || (cp.State == checkpoint.Idle && cp.Failure == "" &&
		(cp.CompactRequested || cp.ResumeRequested || len(r.Pending) != 0))
}

// The record is authoritative. Publish the durable hint before making work
// visible, and remove it after the record becomes idle. A crash can leave an
// extra hint but cannot leave a runnable record without one.
func (s *Store) save(ctx context.Context, r *record) error {
	path := s.readyPath(r.Ref)
	ready := runnable(r)
	if ready {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := s.write(ctx, string(r.Ref.WorkspaceID), path, r.Ref); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if err := jsonfile.SyncDir(filepath.Dir(path)); err != nil {
			return err
		}
	}
	if err := s.write(ctx, string(r.Ref.WorkspaceID), s.agentPath(r.Ref), r); err != nil {
		return err
	}
	if !ready {
		// An obsolete hint is harmless and will be repaired by ListRunnable.
		_ = os.Remove(path)
	}
	return nil
}

func (s *Store) Commit(ctx context.Context, ref protocol.AgentRef, expected protocol.Revision, next checkpoint.Checkpoint, messages []protocol.Message) (protocol.Revision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r, err := s.read(ctx, ref)
	if err != nil {
		return 0, err
	}
	if r.Revision != expected || next.ConsumedThrough < r.Checkpoint.ConsumedThrough ||
		next.ConsumedThrough > r.LastSequence || next.LastModelInputThrough < r.Checkpoint.LastModelInputThrough ||
		next.LastModelInputThrough > r.Checkpoint.HistoryThrough || next.HistoryThrough != r.Checkpoint.HistoryThrough+history.Seq(len(messages)) {
		return 0, protocol.ErrConflict
	}
	prev := r.Checkpoint
	for _, message := range messages {
		if message.Kind == protocol.ToolCall {
			if _, found, err := s.lookupReceipt(ctx, r, callKey(message.CallID)); err != nil {
				return 0, err
			} else if found {
				return 0, fmt.Errorf("%w: duplicate tool call ID %q", protocol.ErrModelProtocol, message.CallID)
			}
		}

		r.History = append(r.History, history.Entry{Seq: r.sealedThrough() + history.Seq(len(r.History)) + 1, Message: message})
	}
	consumed := next.ConsumedThrough - prev.ConsumedThrough
	r.Checkpoint = next
	// Result receipts are published with the mailbox append. Drop only calls
	// whose matching result is consumed by this exact checkpoint.
	cloned := false
	for _, event := range r.Pending[:consumed] {
		if event.Kind != protocol.ToolResult {
			continue
		}
		if next.ToolCalls[event.CallID] != event.ID {
			return 0, protocol.ErrConflict
		}
		if !cloned {
			r.Checkpoint.ToolCalls = maps.Clone(next.ToolCalls)
			cloned = true
		}
		delete(r.Checkpoint.ToolCalls, event.CallID)
	}
	r.Pending = r.Pending[consumed:]
	// Attribute usage only to the final output sequence of the actual model turn.
	// Earlier replies in a parallel batch must not see later output usage.
	if next.ContextUsage != nil && len(messages) > 0 {
		switch messages[len(messages)-1].Kind {
		case protocol.AssistantMessage, protocol.ToolCall:
			r.UsageTail = append(r.UsageTail, usagePoint{Through: next.HistoryThrough, Version: next.ContextVersion, Usage: *next.ContextUsage})
		}
	}
	if next.ContextVersion != prev.ContextVersion {
		if next.PreserveModelState || next.ContextVersion != prev.ContextVersion+1 {
			return 0, protocol.ErrInvalid
		}
		model := ""
		if prev.ContextUsage != nil {
			model = prev.ContextUsage.Model
		}
		if err := s.snapshot(ctx, r, model, false); err != nil {
			return 0, err
		}
	} else {
		r.Checkpoint.SnapshotRef = prev.SnapshotRef
		if err := s.seal(ctx, r, false); err != nil {
			return 0, err
		}
	}
	oldModel := r.Model
	oldSlot := r.ExchangeSlot
	if err := s.stageExchange(ctx, r); err != nil {
		return 0, err
	}
	r.Revision++
	if err := s.stageModel(ctx, r); err != nil {
		return 0, err
	}
	if err := s.save(ctx, r); err != nil {
		return 0, err
	}
	if oldModel != nil && oldModel != r.Model {
		_ = os.Remove(s.modelPath(ref, oldModel.Slot))
	}
	if oldSlot != 0 && oldSlot != r.ExchangeSlot {
		_ = os.Remove(s.exchangePath(ref, oldSlot))
	}
	return r.Revision, nil
}

func (s *Store) Park(ctx context.Context, ref protocol.AgentRef, expected protocol.Revision) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	r, err := s.read(ctx, ref)
	if err != nil {
		return false, err
	}
	if r.Revision != expected || r.Checkpoint.State != checkpoint.Running {
		return false, protocol.ErrConflict
	}
	if len(r.Pending) != 0 || len(r.Checkpoint.Deliveries) != 0 {
		return false, nil
	}
	r.Checkpoint.RunStarted = time.Time{}
	r.Checkpoint.ParkAfterDelivery = false
	r.Checkpoint.State = checkpoint.Idle
	r.Revision++
	if err := s.save(ctx, r); err != nil {
		return false, err
	}
	return true, nil
}

func eventFingerprint(event protocol.Event) (string, error) {
	raw, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	return fileKey(string(raw)), nil
}

// ConfirmEvent accepts only an event already durably written with the same contents.
func (s *Store) ConfirmEvent(ctx context.Context, ref protocol.AgentRef, event protocol.Event) error {
	fingerprint, err := eventFingerprint(event)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := s.read(ctx, ref)
	if err != nil {
		return err
	}
	prior, ok, err := s.lookupReceipt(ctx, r, eventKey(event.ID))
	if err != nil {
		return err
	}
	if !ok || prior.Fingerprint != fingerprint {
		return protocol.ErrConflict
	}
	return nil
}

func (s *Store) Append(ctx context.Context, ref protocol.AgentRef, event protocol.Event) (protocol.EventSeq, error) {
	fingerprint, err := eventFingerprint(event)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r, err := s.read(ctx, ref)
	if err != nil {
		return 0, err
	}
	return s.appendLocked(ctx, r, event, fingerprint)
}

func (s *Store) appendLocked(ctx context.Context, r *record, event protocol.Event, fingerprint string) (protocol.EventSeq, error) {
	ref := r.Ref
	prior, ok, err := s.lookupReceipt(ctx, r, eventKey(event.ID))
	if err != nil {
		return 0, err
	}
	if ok {
		if prior.Fingerprint != fingerprint {
			return 0, protocol.ErrConflict
		}
		// A previous write can have renamed the record before directory sync failed.
		if err := jsonfile.SyncDir(filepath.Dir(s.agentPath(ref))); err != nil {
			return 0, err
		}
		return prior.Sequence, nil
	}
	if event.Kind == protocol.ToolResult {
		result, ok := r.Checkpoint.ToolCalls[event.CallID]
		if !ok {
			if _, found, err := s.lookupReceipt(ctx, r, callKey(event.CallID)); err != nil {
				return 0, err
			} else if found {
				return 0, protocol.ErrConflict
			}
			return 0, protocol.ErrNotFound
		}
		if result != "" {
			return 0, protocol.ErrConflict
		}
		// The call receipt below also rejects a second, still-pending
		// result without a linear scan of the mailbox.
	}
	if (event.Kind == protocol.UserMessage || event.Kind == protocol.ExternalEvent) &&
		r.Checkpoint.State != checkpoint.Stopped && r.Checkpoint.Failure != "" && r.Checkpoint.FailureCode != "model_rejected" {
		r.Checkpoint.Failure = ""
		r.Checkpoint.FailureCode = ""
		r.Revision++
	}
	r.LastSequence++
	r.Pending = append(r.Pending, protocol.QueuedEvent{Seq: r.LastSequence, ReceivedAt: time.Now().UTC(), Event: event})
	batch := map[string]receipt{eventKey(event.ID): {Sequence: r.LastSequence, Fingerprint: fingerprint}}
	if event.Kind == protocol.ToolResult {
		batch[callKey(event.CallID)] = receipt{Sequence: r.LastSequence, Fingerprint: eventKey(event.ID)}
	}
	if err := s.stageReceipts(ctx, r.Ref, &r.Receipts, 0, batch); err != nil {
		return 0, err
	}
	if err := s.save(ctx, r); err != nil {
		return 0, err
	}
	return r.LastSequence, nil
}

func (s *Store) ListRunnable(ctx context.Context, limit int) ([]protocol.AgentRef, error) {
	if limit < 1 {
		return nil, protocol.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := os.Open(filepath.Join(s.root, "ready"))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var refs []protocol.AgentRef
	for len(refs) < limit {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		names, err := dir.Readdirnames(limit - len(refs))
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		for _, name := range names {
			if len(name) != 133 || filepath.Ext(name) != ".json" {
				continue
			}
			path := filepath.Join(dir.Name(), name)
			var ref protocol.AgentRef
			if err := s.readReady(ctx, path, &ref); err != nil {
				return nil, err
			}
			if s.readyPath(ref) != path {
				return nil, fmt.Errorf("invalid ready record %q", name)
			}
			r, err := s.read(ctx, ref)
			if errors.Is(err, protocol.ErrNotFound) || (err == nil && !runnable(r)) {
				if err := os.Remove(path); err != nil {
					return nil, err
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			if rec := r.Checkpoint.Recovery; rec != nil && r.Checkpoint.FailureNoticeID == "" && time.Now().Before(rec.Next) {
				continue
			}
			if time.Now().Before(r.Checkpoint.RetryAfter) || time.Now().Before(r.Checkpoint.CompactRetryAt) {
				continue
			}
			refs = append(refs, ref)
		}
		if len(names) == 0 {
			break
		}
	}
	return refs, nil
}

func (s *Store) ReadAfter(ctx context.Context, ref protocol.AgentRef, after protocol.EventSeq) ([]protocol.QueuedEvent, error) {
	r, err := s.load(ctx, ref)
	if err != nil {
		return nil, err
	}
	first := min(max(after, r.Checkpoint.ConsumedThrough), r.LastSequence) - r.Checkpoint.ConsumedThrough
	return r.Pending[first:], nil
}

func (s *Store) PendingCount(ctx context.Context, ref protocol.AgentRef, after protocol.EventSeq) (int, error) {
	r, err := s.load(ctx, ref)
	if err != nil {
		return 0, err
	}
	return int(r.LastSequence - min(max(after, r.Checkpoint.ConsumedThrough), r.LastSequence)), nil
}

func (s *Store) ReadHistory(ctx context.Context, ref protocol.AgentRef, after, through history.Seq) ([]history.Entry, error) {
	return s.ReadActiveHistory(ctx, ref, after, through, history.All(through))
}

// ReadSnapshot projects one record without decoding history, event bodies or model state.
func (s *Store) ReadSnapshot(ctx context.Context, ref protocol.AgentRef) (checkpoint.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var r struct {
		Format     int               `json:"format"`
		Ref        protocol.AgentRef `json:"ref"`
		Revision   protocol.Revision `json:"revision"`
		Last       protocol.EventSeq `json:"last_sequence"`
		Checkpoint struct {
			checkpoint.Status
			History  history.Seq          `json:"history_through"`
			Consumed protocol.EventSeq    `json:"consumed_through"`
			Resume   bool                 `json:"resume_requested"`
			Code     string               `json:"failure_code"`
			Rec      *checkpoint.Recovery `json:"model_recovery"`
			Queue    []struct{}           `json:"deliveries"`
		} `json:"checkpoint"`
	}
	if err := ctx.Err(); err != nil {
		return checkpoint.Status{}, err
	}
	if err := s.readFile(ctx, string(ref.WorkspaceID), s.agentPath(ref), &r); err != nil {
		return checkpoint.Status{}, storeError(err)
	}
	if r.Format != recordVersion {
		return checkpoint.Status{}, protocol.ErrInvalid
	}
	cp := r.Checkpoint
	if r.Ref != ref || r.Revision == 0 || cp.Consumed > r.Last {
		return checkpoint.Status{}, protocol.ErrConflict
	}
	st := cp.Status
	st.Revision, st.Pending, st.Deliveries = r.Revision, int(r.Last-cp.Consumed), len(cp.Queue)
	st.HistoryThrough, st.ResumeRequested, st.FailureCode, st.Recovery = cp.History, cp.Resume, cp.Code, cp.Rec
	return st, nil
}
