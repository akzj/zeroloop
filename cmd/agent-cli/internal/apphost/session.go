package apphost

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

var agentIDPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

type SessionMeta struct {
	// The original flat fields still store the local workspace without migration.
	ActiveWorkspace string                      `json:"active_workspace,omitempty"`
	Workspaces      map[string]WorkspaceMeta    `json:"workspaces,omitempty"`
	ActiveAgent     string                      `json:"active_agent"`
	Agents          map[string]SessionAgentMeta `json:"agents"`
}

type WorkspaceMeta struct {
	ActiveAgent string                      `json:"active_agent"`
	Agents      map[string]SessionAgentMeta `json:"agents"`
}

type SessionAgentMeta struct {
	LLMID         string `json:"llm_id"`
	CompactWindow *int64 `json:"compact_window_tokens,omitempty"`
}

func SessionMetaPath(statePath string) string {
	return filepath.Join(filepath.Dir(statePath), "session.json")
}

func LoadSessionMeta(path string) (SessionMeta, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return SessionMeta{Agents: map[string]SessionAgentMeta{}}, nil
		}
		return SessionMeta{}, err
	}
	var meta SessionMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return SessionMeta{}, fmt.Errorf("decode session meta: %w", err)
	}
	if meta.Agents == nil {
		meta.Agents = map[string]SessionAgentMeta{}
	}
	return meta, nil
}

func SaveSessionMeta(path string, meta SessionMeta) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func ValidateAgentID(id string) error {
	if !agentIDPattern.MatchString(id) {
		return fmt.Errorf("agent id must match %s", agentIDPattern.String())
	}
	return nil
}
