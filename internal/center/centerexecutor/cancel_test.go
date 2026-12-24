package centerexecutor

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type cancelStore struct {
	storeprotocol.Dispatch
	requested atomic.Bool
	checks    atomic.Int32
}

func (*cancelStore) Attach(context.Context, string, string) (storeprotocol.Session, error) {
	return storeprotocol.Session{Epoch: 1}, nil
}
func (s *cancelStore) Job(context.Context, string) (storeprotocol.Job, error) {
	s.checks.Add(1)
	return storeprotocol.Job{IssuedTo: storeprotocol.Session{Epoch: 1}, DispatchID: "dispatch", CancelRequested: s.requested.Load()}, nil
}

func TestCancelHintAndFallback(t *testing.T) {
	for _, mode := range []string{"during-dispatch", "event", "lost-event"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := &cancelStore{}
				st.requested.Store(mode == "during-dispatch")
				c, err := (centerschedule.Scheduler{Store: st}).Attach(t.Context(), "executor")
				if err != nil {
					t.Fatal(err)
				}
				wake, result := make(chan struct{}, 1), make(chan struct{})
				done := make(chan error, 1)
				stopped, writes := false, 0
				frame := centerprotocol.ExecutorFrame{Type: "cancel", JobID: "job", DispatchID: "dispatch"}
				go func() {
					done <- waitForResult(t.Context(), c, result, frame, func(got centerprotocol.ExecutorFrame) error {
						if got.JobID != frame.JobID || got.DispatchID != frame.DispatchID {
							t.Error("wrong cancellation")
						}
						writes++
						return nil
					}, func(id string) (<-chan struct{}, func()) {
						if id != "job" || st.checks.Load() != 0 {
							t.Error("subscription must precede lookup")
						}
						return wake, func() { stopped = true }
					})
				}()
				synctest.Wait()
				if mode != "during-dispatch" {
					wake <- struct{}{}
					synctest.Wait()
					if writes != 0 || st.checks.Load() != 2 {
						t.Fatal("hint must recheck before sending")
					}
					st.requested.Store(true)
					if mode == "event" {
						wake <- struct{}{}
					} else {
						time.Sleep(2 * time.Second)
					}
					synctest.Wait()
				}
				if writes != 1 {
					t.Fatalf("cancel writes: %d", writes)
				}
				wake <- struct{}{}
				time.Sleep(3 * time.Second)
				close(result)
				if err := <-done; err != nil || writes != 1 || !stopped {
					t.Fatalf("err=%v writes=%d stopped=%v", err, writes, stopped)
				}
			})
		})
	}
}
