package centertask

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FileReplay is a durable ReplayGuard backed by a JSON map on disk.
type FileReplay struct {
	path string
	mu   sync.Mutex
	seen map[string]time.Time
}

func OpenFileReplay(path string) (*FileReplay, error) {
	if path == "" {
		return nil, ErrInvalid
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f := &FileReplay{path: abs, seen: map[string]time.Time{}}
	data, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &f.seen); err != nil {
		return nil, err
	}
	if f.seen == nil {
		f.seen = map[string]time.Time{}
	}
	return f, nil
}

func (f *FileReplay) Reserve(jobID string, until time.Time) error {
	if jobID == "" || until.IsZero() {
		return ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	for id, exp := range f.seen {
		if !now.Before(exp) {
			delete(f.seen, id)
		}
	}
	if _, ok := f.seen[jobID]; ok {
		return ErrReplay
	}
	f.seen[jobID] = until
	if err := f.persist(); err != nil {
		delete(f.seen, jobID)
		return err
	}
	return nil
}

func (f *FileReplay) persist() error {
	dirPath := filepath.Dir(f.path)
	tmp, err := os.CreateTemp(dirPath, ".replay-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	enc := json.NewEncoder(tmp)
	err = enc.Encode(f.seen)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.path)
}
