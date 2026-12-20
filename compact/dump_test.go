package compact_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/compact"
	"github.com/akzj/zeroloop/history"
)

func TestDumpRun(t *testing.T) {
	dir := t.TempDir()
	run, err := compact.NewRunDir(dir, "agent1")
	if err != nil {
		t.Fatal(err)
	}
	before := compact.Snapshot{At: time.Now().UTC(), Entries: []history.Entry{{Seq: 1}}, Blocks: nil}
	after := compact.Snapshot{At: time.Now().UTC(), Summary: "mem", ContextFrom: 2}
	if err := compact.DumpRun(run, before, after, "intent body"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"before.json", "after.json", "intent.txt"} {
		if _, err := os.Stat(filepath.Join(run, name)); err != nil {
			t.Fatal(err)
		}
	}
}
