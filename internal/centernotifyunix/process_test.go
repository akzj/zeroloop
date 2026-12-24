package centernotifyunix

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/serviceunix"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/rpc"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestServiceChild(t *testing.T) {
	mode, socket := os.Getenv("ZL_TEST_CHILD"), os.Getenv("ZL_TEST_SOCKET")
	if mode == "" {
		return
	}
	var h http.Handler
	switch mode {
	case "notify":
		h = Handler()
	case "store":
		s, err := storeimpl.OpenJSON(filepath.Join(filepath.Dir(socket), "store.json"))
		if err != nil {
			t.Fatal(err)
		}
		h = rpc.Handler(s)
	default:
		t.Fatalf("unexpected test service %q", mode)
	}
	l, err := serviceunix.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := (&http.Server{Handler: h, ReadHeaderTimeout: time.Second}).Serve(l); err != nil {
		t.Fatal(err)
	}
}

func TestDriveRecoversWithoutSeparateNotifyProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("private Unix sockets")
	}
	dir, err := os.MkdirTemp("/tmp", "zl-notify-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	storeSock := filepath.Join(dir, "store.sock")
	notifySock := filepath.Join(dir, "notify.sock")
	defer startChild(t, ctx, "store", storeSock)()
	stopNotify := startChild(t, ctx, "notify", notifySock)
	defer stopNotify()
	n := NewClient(notifySock)
	defer n.CloseIdleConnections()
	hints := n.Watch(ctx)
	// Delivery has no durability or subscription barrier; a test hint can be
	// missed before the first poll. Retry until this fixture observes one.
	for received := false; !received; {
		n.Hint(centerprotocol.DispatchHint{ExecutorID: "node"})
		select {
		case h, ok := <-hints:
			if !ok || h.ExecutorID != "node" {
				t.Fatalf("hint: %+v, %v", h, ok)
			}
			received = true
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal("fixture did not observe a real hint", ctx.Err())
		}
	}
	a, b := storeclient.NewClient(storeSock), storeclient.NewClient(storeSock)
	defer a.CloseIdleConnections()
	defer b.CloseIdleConnections()
	if _, err := a.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	auth := storetest.Grant(t, a, "node")
	firstRead := &observeRead{Dispatch: b, seen: make(chan struct{})}
	receiver := centerschedule.Scheduler{CenterID: "b", Store: firstRead}
	conn, err := receiver.Attach(ctx, "node")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stopNotify()
	driveCtx, stopDrive := context.WithCancel(ctx)
	defer stopDrive()
	done := make(chan error, 1)
	offers := make(chan centerprotocol.ExecutorFrame, 1)
	go func() {
		done <- conn.SendNext(driveCtx, 15*time.Millisecond, hints, func(offer centerprotocol.ExecutorFrame) error {
			offers <- offer
			return nil
		})
	}()
	select {
	case <-firstRead.seen:
	case <-ctx.Done():
		t.Fatal("initial Store read did not complete", ctx.Err())
	}
	if _, err := a.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "opaque", Authorization: auth})); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if offer := <-offers; offer.JobID != "job" {
		t.Fatalf("offer = %+v", offer)
	}
}

func startChild(t *testing.T, ctx context.Context, mode, socket string) func() {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestServiceChild$")
	cmd.Env = append(os.Environ(), "ZL_TEST_CHILD="+mode, "ZL_TEST_SOCKET="+socket)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(stop)
	for {
		c, err := net.DialTimeout("unix", socket, 50*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return stop
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s fixture unavailable: %v", mode, err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

type observeRead struct {
	storeprotocol.Dispatch
	seen chan struct{}
	once sync.Once
}

func (s *observeRead) PrepareDispatch(ctx context.Context, q storeprotocol.DispatchRequest) (storeprotocol.PreparedDispatch, error) {
	job, err := s.Dispatch.PrepareDispatch(ctx, q)
	s.once.Do(func() { close(s.seen) })
	return job, err
}
