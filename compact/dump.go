package compact

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/akzj/zeroloop/history"
)

// Snapshot is the JSON shape written for before/after debug dumps.
type Snapshot struct {
	At              time.Time          `json:"at"`
	PreviousSummary string             `json:"previous_summary,omitempty"`
	Summary         string             `json:"summary,omitempty"`
	ContextFrom     history.Seq        `json:"context_from,omitempty"`
	Boundary        int                `json:"boundary,omitempty"`
	Entries         []history.Entry    `json:"entries"`
	Blocks          []PositionedBlock  `json:"blocks"`
	Intent          string             `json:"intent,omitempty"`
	Details         *Details           `json:"details,omitempty"`
}

// DumpRun writes before.json, after.json, and optional intent.txt under dir.
func DumpRun(dir string, before, after Snapshot, intent string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "before.json"), before); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "after.json"), after); err != nil {
		return err
	}
	if intent != "" {
		if err := os.WriteFile(filepath.Join(dir, "intent.txt"), []byte(intent+"\n"), 0o600); err != nil {
			return err
		}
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
	dir := filepath.Join(root, name)
	return dir, os.MkdirAll(dir, 0o700)
}
