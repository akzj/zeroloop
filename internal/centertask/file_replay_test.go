package centertask

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestFileReplayRejectsDoubleReserveAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay.json")
	f, err := OpenFileReplay(path)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := f.Reserve("job-1", until); err != nil {
		t.Fatal(err)
	}
	if err := f.Reserve("job-1", until); !errors.Is(err, ErrReplay) {
		t.Fatalf("double reserve: %v", err)
	}

	reopened, err := OpenFileReplay(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Reserve("job-1", until); !errors.Is(err, ErrReplay) {
		t.Fatalf("reopen replay: %v", err)
	}
	if err := reopened.Reserve("job-2", until); err != nil {
		t.Fatal(err)
	}
}
