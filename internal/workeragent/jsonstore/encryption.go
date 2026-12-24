package jsonstore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/protocol"
)

const workspaceKeyFile = "workspace-key.json"

var workspaceID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

type WorkspaceKeys interface {
	CreateWorkspaceStateKey(context.Context, string) (dek, edk []byte, err error)
	OpenWorkspaceStateKey(context.Context, string, []byte) ([]byte, error)
}

type encryptedState struct {
	root   string
	keys   WorkspaceKeys
	mu     sync.Mutex
	loaded map[string]workspaceCipher
}

type workspaceCipher struct {
	id   string
	aead cipher.AEAD
}

type workspaceKey struct {
	Version   int    `json:"version"`
	Workspace string `json:"workspace"`
	EDK       []byte `json:"edk"`
}

type sealedRecord struct {
	Version int    `json:"version"`
	Sealed  []byte `json:"sealed"`
}

type keyCreation int

const (
	openKey keyCreation = iota
	createEmptyKey
	createMigrationKey
)

func (e *encryptedState) key(ctx context.Context, hash, workspace string, creation keyCreation) (workspaceCipher, error) {
	if workspace != "" && (!workspaceID.MatchString(workspace) || fileKey(workspace) != hash) {
		return workspaceCipher{}, protocol.ErrInvalid
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if key, ok := e.loaded[hash]; ok {
		return key, nil
	}
	dir := filepath.Join(e.root, "workspaces", hash)
	path := filepath.Join(dir, workspaceKeyFile)
	var manifest workspaceKey
	err := jsonfile.Read(path, &manifest)
	var raw []byte
	defer func() { clear(raw) }()
	switch {
	case err == nil:
		if manifest.Version != 1 || !workspaceID.MatchString(manifest.Workspace) || fileKey(manifest.Workspace) != hash || len(manifest.EDK) == 0 || len(manifest.EDK) > 8192 {
			return workspaceCipher{}, errors.New("invalid Workspace state key manifest")
		}
		// A prior attempt can have renamed the manifest before directory sync failed.
		if err := jsonfile.SyncDir(dir); err != nil {
			return workspaceCipher{}, err
		}
		raw, err = e.keys.OpenWorkspaceStateKey(ctx, manifest.Workspace, manifest.EDK)
	case errors.Is(err, os.ErrNotExist) && creation != openKey:
		if creation == createEmptyKey {
			if err := cleanUninitializedWorkspace(dir); err != nil {
				return workspaceCipher{}, err
			}
		}
		manifest.Version, manifest.Workspace = 1, workspace
		raw, manifest.EDK, err = e.keys.CreateWorkspaceStateKey(ctx, workspace)
		if err == nil {
			if len(raw) != 32 || len(manifest.EDK) == 0 || len(manifest.EDK) > 8192 {
				return workspaceCipher{}, errors.New("invalid Workspace state key response")
			}
			err = jsonfile.Write(path, manifest)
		}
	case errors.Is(err, os.ErrNotExist):
		return workspaceCipher{}, errors.New("Workspace state key manifest is missing")
	}
	if err != nil {
		return workspaceCipher{}, fmt.Errorf("load Workspace state key: %w", err)
	}
	if len(raw) != 32 {
		return workspaceCipher{}, errors.New("invalid Workspace state key length")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return workspaceCipher{}, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return workspaceCipher{}, err
	}
	loaded := workspaceCipher{id: manifest.Workspace, aead: aead}
	e.loaded[hash] = loaded
	return loaded, nil
}

func cleanUninitializedWorkspace(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !temporaryStateFile(entry) {
			return errors.New("Workspace state exists without its key manifest")
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (e *encryptedState) aad(key workspaceCipher, path string) ([]byte, error) {
	relative, err := filepath.Rel(e.root, path)
	if err != nil {
		return nil, err
	}
	if !filepath.IsLocal(relative) {
		return nil, protocol.ErrInvalid
	}
	return []byte("zeroloop-workspace-state/v1\x00" + key.id + "\x00" + filepath.ToSlash(relative)), nil
}

func (e *encryptedState) write(key workspaceCipher, path string, value any) error {
	aad, err := e.aad(key, path)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	defer clear(raw)
	return jsonfile.Write(path, sealedRecord{Version: 1, Sealed: key.aead.Seal(nil, nil, raw, aad)})
}

func (e *encryptedState) decode(key workspaceCipher, path string, raw []byte, dst any) error {
	var sealed sealedRecord
	if err := json.Unmarshal(raw, &sealed); err != nil || sealed.Version != 1 || len(sealed.Sealed) < key.aead.Overhead() {
		return errors.New("invalid encrypted Workspace state record")
	}
	aad, err := e.aad(key, path)
	if err != nil {
		return err
	}
	plain, err := key.aead.Open(nil, nil, sealed.Sealed, aad)
	if err != nil {
		return fmt.Errorf("authenticate Workspace state record: %w", err)
	}
	defer clear(plain)
	return json.Unmarshal(plain, dst)
}

func (s *Store) readFile(ctx context.Context, workspace, path string, dst any) error {
	return s.readWithKey(ctx, fileKey(workspace), workspace, path, dst)
}

func (s *Store) readWithKey(ctx context.Context, hash, workspace, path string, dst any) error {
	if s.state == nil {
		return jsonfile.Read(path, dst)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	key, err := s.state.key(ctx, hash, workspace, openKey)
	if err != nil {
		return err
	}
	return s.state.decode(key, path, raw, dst)
}

func (s *Store) write(ctx context.Context, workspace, path string, value any) error {
	if s.state == nil {
		return jsonfile.Write(path, value)
	}
	key, err := s.state.key(ctx, fileKey(workspace), workspace, openKey)
	if err != nil {
		return err
	}
	return s.state.write(key, path, value)
}

func (s *Store) readReady(ctx context.Context, path string, ref *protocol.AgentRef) error {
	// The ready filename begins with the workspace directory hash.
	return s.readWithKey(ctx, filepath.Base(path)[:64], "", path, ref)
}

func (s *Store) ReadInbox(ctx context.Context, workspace string, dst any) error {
	if !workspaceID.MatchString(workspace) {
		return protocol.ErrInvalid
	}
	return s.readFile(ctx, workspace, filepath.Join(s.root, "inbox", workspace+".json"), dst)
}

func (s *Store) WriteInbox(ctx context.Context, workspace string, value any) error {
	if !workspaceID.MatchString(workspace) {
		return protocol.ErrInvalid
	}
	return s.write(ctx, workspace, filepath.Join(s.root, "inbox", workspace+".json"), value)
}

func (s *Store) SyncInbox() error {
	return jsonfile.SyncDir(filepath.Join(s.root, "inbox"))
}
