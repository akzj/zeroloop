package jsonstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/protocol"
)

type stateFormat struct {
	Version   int  `json:"version"`
	Migrating bool `json:"migrating,omitempty"`
}

func (s *Store) openState(ctx context.Context, keys WorkspaceKeys, migrate bool) error {
	path := filepath.Join(s.root, "state-format.json")
	var format stateFormat
	err := jsonfile.Read(path, &format)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if keys == nil {
		if err == nil {
			return errors.New("encrypted Worker state requires encryption mode")
		}
		return nil
	}
	if err == nil && format.Version != 1 {
		return errors.New("unsupported encrypted Worker state format")
	}
	s.state = &encryptedState{root: s.root, keys: keys, loaded: make(map[string]workspaceCipher)}
	if errors.Is(err, os.ErrNotExist) {
		legacy, scanErr := s.hasLegacyState()
		if scanErr != nil {
			return scanErr
		}
		format = stateFormat{Version: 1, Migrating: legacy}
		if legacy && !migrate {
			return errors.New("plaintext Worker state requires -migrate-workspace-state")
		}
		if err := jsonfile.Write(path, format); err != nil {
			return err
		}
	}
	// The marker must be durable before writing the first encrypted record.
	if err := jsonfile.SyncDir(s.root); err != nil {
		return err
	}
	if !format.Migrating {
		return nil
	}
	if !migrate {
		return errors.New("interrupted Worker state migration requires -migrate-workspace-state")
	}
	if err := s.migrateState(ctx); err != nil {
		return err
	}
	return jsonfile.Write(path, stateFormat{Version: 1})
}

func (s *Store) hasLegacyState() (bool, error) {
	for _, name := range []string{"workspaces", "ready", "inbox", "usage"} {
		entries, err := os.ReadDir(filepath.Join(s.root, name))
		if err != nil {
			return false, err
		}
		if len(entries) != 0 {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) migrateState(ctx context.Context) error {
	for _, name := range []string{"workspaces", "ready", "inbox", "usage"} {
		root := filepath.Join(s.root, name)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("unexpected Worker state file type: %s", path)
			}
			if temporaryStateFile(entry) {
				// A temporary file left by a stopped writer was never committed.
				if err := os.Remove(path); err != nil {
					return err
				}
				return jsonfile.SyncDir(filepath.Dir(path))
			}
			if entry.Name() == workspaceKeyFile && name == "workspaces" {
				return nil
			}
			if filepath.Ext(path) != ".json" {
				return fmt.Errorf("unexpected Worker state file: %s", path)
			}
			if err := s.migrateFile(ctx, name, path); err != nil {
				return fmt.Errorf("migrate Worker state file %s: %w", path, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func temporaryStateFile(entry fs.DirEntry) bool {
	return entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), ".pending-")
}

func (s *Store) migrateFile(ctx context.Context, kind, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	defer clear(raw)
	var header struct {
		Sealed json.RawMessage
		Ref    protocol.AgentRef
		protocol.AgentRef
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return err
	}
	if header.Sealed != nil {
		hash, workspace, err := migrationLocation(path, kind)
		if err != nil {
			return err
		}
		key, err := s.state.key(ctx, hash, workspace, openKey)
		if err != nil {
			return err
		}
		var decoded map[string]json.RawMessage
		if err := s.state.decode(key, path, raw, &decoded); err != nil {
			return err
		}
		return jsonfile.SyncDir(filepath.Dir(path))
	}

	workspace := string(header.Ref.WorkspaceID)
	switch kind {
	case "workspaces":
		if strings.HasPrefix(filepath.Base(path), "history-") {
			var obj historyObject
			if json.Unmarshal(raw, &obj) != nil || obj.Version != recordVersion || filepath.Dir(path) != s.workspace(header.Ref.WorkspaceID) {
				return protocol.ErrInvalid
			}
		} else if strings.HasPrefix(filepath.Base(path), "receipts-") {
			var page receiptPage
			if json.Unmarshal(raw, &page) != nil || !page.valid() || page.Ref.AgentID == "" || s.receiptPath(page.Ref, page.Prefix, page.Slot) != path {
				return protocol.ErrInvalid
			}
		} else if strings.HasPrefix(filepath.Base(path), "model-") {
			if header.Ref.AgentID == "" || (path != s.modelPath(header.Ref, 1) && path != s.modelPath(header.Ref, 2)) {
				return protocol.ErrInvalid
			}
		} else if strings.HasPrefix(filepath.Base(path), "exchange-") {
			if header.Ref.AgentID == "" || (path != s.exchangePath(header.Ref, 1) && path != s.exchangePath(header.Ref, 2)) {
				return protocol.ErrInvalid
			}
		} else if header.Ref.AgentID == "" || s.agentPath(header.Ref) != path {
			return protocol.ErrInvalid
		}
	case "usage":
		workspace = string(header.WorkspaceID)
		if !strings.HasPrefix(filepath.Base(path), fileKey(workspace)+"-") {
			return protocol.ErrInvalid
		}
	case "ready":
		workspace = string(header.WorkspaceID)
		if header.AgentID == "" || s.readyPath(header.AgentRef) != path {
			return protocol.ErrInvalid
		}
	case "inbox":
		workspace = strings.TrimSuffix(filepath.Base(path), ".json")
		if filepath.Join(s.root, "inbox", workspace+".json") != path {
			return protocol.ErrInvalid
		}
	}
	if !workspaceID.MatchString(workspace) {
		return protocol.ErrInvalid
	}
	hash := fileKey(workspace)
	if err := jsonfile.MakeDir(s.workspace(protocol.WorkspaceID(workspace))); err != nil {
		return err
	}
	if err := jsonfile.SyncDir(filepath.Join(s.root, "workspaces")); err != nil {
		return err
	}
	key, err := s.state.key(ctx, hash, workspace, createMigrationKey)
	if err != nil {
		return err
	}
	return s.state.write(key, path, json.RawMessage(raw))
}

func migrationLocation(path, kind string) (hash, workspace string, err error) {
	name := filepath.Base(path)
	switch kind {
	case "workspaces":
		return filepath.Base(filepath.Dir(path)), "", nil
	case "usage":
		if len(name) > 65 {
			return name[:64], "", nil
		}
	case "ready":
		if len(name) == 133 {
			return name[:64], "", nil
		}
	case "inbox":
		workspace := strings.TrimSuffix(name, ".json")
		return fileKey(workspace), workspace, nil
	}
	return "", "", protocol.ErrInvalid
}
