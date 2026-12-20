package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

var agentIDPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

type sessionMeta struct {
	ActiveAgent string                     `json:"active_agent"`
	Agents      map[string]sessionAgentMeta `json:"agents"`
}

type sessionAgentMeta struct {
	LLMID string `json:"llm_id"`
}

func sessionMetaPath(statePath string) string {
	return filepath.Join(filepath.Dir(statePath), "session.json")
}

func loadSessionMeta(path string) (sessionMeta, error) {
	raw, err := os.ReadFile(path)
	if errorsIsNotExist(err) {
		return sessionMeta{Agents: map[string]sessionAgentMeta{}}, nil
	}
	if err != nil {
		return sessionMeta{}, err
	}
	var meta sessionMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return sessionMeta{}, fmt.Errorf("decode session meta: %w", err)
	}
	if meta.Agents == nil {
		meta.Agents = map[string]sessionAgentMeta{}
	}
	return meta, nil
}

func saveSessionMeta(path string, meta sessionMeta) error {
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

func errorsIsNotExist(err error) bool {
	return err != nil && os.IsNotExist(err)
}

func validateAgentID(id string) error {
	if !agentIDPattern.MatchString(id) {
		return fmt.Errorf("agent id must match %s", agentIDPattern.String())
	}
	return nil
}
