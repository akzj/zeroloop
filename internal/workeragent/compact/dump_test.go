package compact_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/workeragent/compact"
	"github.com/akzj/zeroloop/pkg/engine/history"
)

func TestDumpRun(t *testing.T) {
	dir := t.TempDir()
	run, err := compact.NewRunDir(dir, "agent1")
	if err != nil {
		t.Fatal(err)
	}
	other, err := compact.NewRunDir(dir, "agent1")
	if err != nil || other == run {
		t.Fatalf("second run dir %q: %v", other, err)
	}
	before := compact.Snapshot{At: time.Now().UTC(), Entries: []history.Entry{{Seq: 1}}, Blocks: nil}
	after := compact.Snapshot{At: time.Now().UTC(), Summary: "mem", BlocksToRemove: []string{"1"}}
	if err := compact.DumpRun(run, before, after); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"before.json", "after.json"} {
		if _, err := os.Stat(filepath.Join(run, name)); err != nil {
			t.Fatal(err)
		}
	}
}
