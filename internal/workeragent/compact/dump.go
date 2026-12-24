package compact

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/akzj/zeroloop/pkg/engine/history"
)

// Snapshot is the JSON shape written for before/after debug dumps.
type Snapshot struct {
	At              time.Time         `json:"at"`
	PreviousSummary string            `json:"previous_summary,omitempty"`
	Summary         string            `json:"summary,omitempty"`
	BlocksToRemove  []string          `json:"blocks_to_remove,omitempty"`
	Entries         []history.Entry   `json:"entries"`
	Blocks          []PositionedBlock `json:"blocks"`
}

// DumpRun writes before.json, after.json,  under dir.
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
	dir := filepath.Join(root, name)
	return dir, os.MkdirAll(dir, 0o700)
}
