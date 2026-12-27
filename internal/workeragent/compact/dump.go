package compact

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

// Snapshot is the JSON shape written for before/after debug dumps.
type Snapshot struct {
	Agent                 protocol.AgentRef                             `json:"agent"`
	Manual                bool                                          `json:"manual"`
	LastModelInputThrough history.Seq                                   `json:"last_model_input_through"`
	LastUsageTokens       int64                                         `json:"last_usage_tokens,omitempty"`
	Protected             map[history.Seq]modelcontext.ProtectionReason `json:"protected,omitempty"`
	Intent                string                                        `json:"intent,omitempty"`
	Removed               []history.Seq                                 `json:"removed,omitempty"`
	At                    time.Time                                     `json:"at"`
	PreviousSummary       string                                        `json:"previous_summary,omitempty"`
	Summary               string                                        `json:"summary,omitempty"`
	BlocksToRemove        []string                                      `json:"blocks_to_remove,omitempty"`
	Entries               []history.Entry                               `json:"entries"`
	Blocks                []PositionedBlock                             `json:"blocks"`
}

// DumpApplied projects the same frozen active history used for selection. Never
// materialize decrypted imageHistory, provider requests or reasoning in dumps.
func DumpApplied(root string, agent protocol.AgentRef, manual bool, started time.Time, in Input, result Result) error {
	dir, err := NewRunDir(root, string(agent.AgentID))
	if err != nil {
		return err
	}
	removed := make(map[history.Seq]bool, len(result.Remove))
	for _, seq := range result.Remove {
		removed[seq] = true
	}
	kept := make([]history.Entry, 0, len(in.Entries))
	for _, entry := range in.Entries {
		if !removed[entry.Seq] {
			kept = append(kept, entry)
		}
	}
	before := beforeSnapshot(agent, manual, started, in)
	after := Snapshot{Agent: agent, Manual: manual, At: time.Now().UTC(), LastModelInputThrough: in.LastModelInputThrough,
		Intent: result.Intent, BlocksToRemove: result.BlocksToRemove, Removed: result.Remove, Summary: result.Summary,
		Entries: kept, Blocks: BuildMessageBlocks(kept)}
	return DumpRun(dir, before, after)
}

func beforeSnapshot(agent protocol.AgentRef, manual bool, started time.Time, in Input) Snapshot {
	return Snapshot{Agent: agent, Manual: manual, At: started, LastModelInputThrough: in.LastModelInputThrough,
		LastUsageTokens: in.TotalTokens, PreviousSummary: in.PreviousSummary, Entries: in.Entries, Blocks: BuildMessageBlocks(in.Entries),
		Protected: modelcontext.ProtectedEntries(in.Entries, in.LastModelInputThrough)}
}

// Failure contains only diagnostic metadata, never raw API errors or prompts.
type Failure struct {
	Phase      string `json:"phase"`
	Code       string `json:"code"`
	HTTPStatus int    `json:"http_status,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

func DumpFailure(root string, agent protocol.AgentRef, manual bool, started time.Time, in Input, failure Failure) error {
	dir, err := NewRunDir(root, string(agent.AgentID))
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "error.json"), failure); err != nil {
		return err
	}
	if in.Entries == nil {
		return nil
	}
	return writeJSON(filepath.Join(dir, "before.json"), beforeSnapshot(agent, manual, started, in))
}

// DumpRun writes before.json and after.json under dir.
func DumpRun(dir string, before, after Snapshot) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "before.json"), before); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "after.json"), after); err != nil {
		return err
	}

	return nil
}

func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o600)
}

// NewRunDir creates a timestamped directory under root for one compact run.
func NewRunDir(root, agentID string) (string, error) {
	name := fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102-150405"), agentID)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, name+"-")
}
