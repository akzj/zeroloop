package jsonstore

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/protocol"
)

func (s *Store) SaveUsage(ctx context.Context, workspace, id string, v any) error {
	if !workspaceID.MatchString(workspace) || !workspaceID.MatchString(id) {
		return protocol.ErrInvalid
	}
	return s.write(ctx, workspace, filepath.Join(s.root, "usage", fileKey(workspace)+"-"+id+".json"), v)
}
func UsageInWorkspace(path, ws string) bool {
	return strings.HasPrefix(filepath.Base(path), fileKey(ws)+"-")
}
func (s *Store) UsageFiles() ([]string, error) {
	return filepath.Glob(filepath.Join(s.root, "usage", "*.json"))
}
func (s *Store) PendingUsage(ctx context.Context, path string, v any) error {
	name := filepath.Base(path)
	if filepath.Dir(path) != filepath.Join(s.root, "usage") || len(name) < 66 || !strings.HasSuffix(name, ".json") {
		return protocol.ErrInvalid
	}
	return s.readWithKey(ctx, name[:64], "", path, v)
}
func (s *Store) AckUsage(path string) error {
	if filepath.Dir(path) != filepath.Join(s.root, "usage") {
		return protocol.ErrInvalid
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return jsonfile.SyncDir(filepath.Dir(path))
}
