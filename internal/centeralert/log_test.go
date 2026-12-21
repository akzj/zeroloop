package centeralert

import (
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

func TestAlertAppendRecentAndReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "alerts.json")
	log, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(ctx, "203.0.113.9", centerpolicy.IPAlert, "/v1/session", ""); err != nil {
		t.Fatal(err)
	}
	if err := log.Append(ctx, "198.51.100.1", centerpolicy.IPReject, "/v1/admin/policy", ""); err != nil {
		t.Fatal(err)
	}
	if err := log.Append(ctx, "203.0.113.9", centerpolicy.IPSuspend, "/v1/jobs", "node-a"); err != nil {
		t.Fatal(err)
	}
	rows, err := log.Recent(ctx, 10)
	if err != nil || len(rows) != 3 || rows[0].Action != centerpolicy.IPSuspend || rows[0].NodeID != "node-a" {
		t.Fatalf("recent: %+v %v", rows, err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reopened.Recent(ctx, 2)
	if err != nil || len(again) != 2 || again[1].Address != "198.51.100.1" {
		t.Fatalf("reopen: %+v %v", again, err)
	}
	if err := log.Append(ctx, "", centerpolicy.IPAlert, "/", ""); err == nil {
		t.Fatal("empty address accepted")
	}
}
