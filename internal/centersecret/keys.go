package centersecret

import (
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"os"
	"path/filepath"
	"strings"
)

func LoadKey(path string, create bool) (*ecdh.PrivateKey, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() != 32 {
			return nil, ErrInvalid
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		defer clear(raw)
		return ecdh.X25519().NewPrivateKey(raw)
	}
	if !create || !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	raw := key.Bytes()
	defer clear(raw)
	_, err = f.Write(raw)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return key, jsonfile.SyncDir(filepath.Dir(path))
}

func LoadKeyRing(dir string) (map[string]*ecdh.PrivateKey, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	keys := make(map[string]*ecdh.PrivateKey)
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".key") {
			continue
		}
		private, err := LoadKey(filepath.Join(dir, entry.Name()), false)
		if err != nil {
			return nil, err
		}
		keys[KeyID(private.PublicKey().Bytes())] = private
	}
	return keys, nil
}
