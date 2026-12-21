package jsonstore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/protocol"
)

func (s *Store) read() (*database, error) {
	raw := s.memory
	if s.path != "" {
		var err error
		raw, err = os.ReadFile(s.path)
		if err != nil {
			return nil, err
		}
	}
	var data database
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("decode %s: %w", s.path, err)
	}
	if (data.Version != formatVersion && data.Version != 1) || data.Workspaces == nil {
		return nil, fmt.Errorf("invalid or unsupported zeroloop data file %s", s.path)
	}
	if data.Version == 1 {
		var legacy struct {
			Workspaces map[protocol.WorkspaceID]map[protocol.AgentID]struct {
				Checkpoint struct{ Messages []protocol.Message }
			}
		}
		if err := json.Unmarshal(raw, &legacy); err != nil {
			return nil, fmt.Errorf("decode v1 history: %w", err)
		}
		for workspace, agents := range data.Workspaces {
			for id, agent := range agents {
				if agent == nil {
					continue
				}
				messages := legacy.Workspaces[workspace][id].Checkpoint.Messages
				for i, message := range messages {
					agent.History = append(agent.History, history.Entry{Seq: history.Seq(i) + 1, Message: message})
				}
				agent.Checkpoint.HistoryThrough = history.Seq(len(messages))
			}
		}
	}
	return &data, nil
}

func (s *Store) write(data *database) error {
	if s.path == "" {
		raw, err := json.Marshal(data)
		if err == nil {
			s.memory = raw
		}
		return err
	}
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	file, err := os.CreateTemp(dir.Name(), ".zeroloop-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), s.path); err != nil {
		return err
	}
	return dir.Sync()
}
