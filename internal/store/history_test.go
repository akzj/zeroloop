package store

import (
	"strconv"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func BenchmarkIdleHistory(b *testing.B) {
	for _, n := range []int{10000, 100000, 1000000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			j := &JSON{now: time.Now}
			j.state.Jobs = make(map[string]storeprotocol.Job, n)
			for i := range n {
				id := strconv.Itoa(i)
				j.state.Jobs[id] = storeprotocol.Job{Spec: storeprotocol.JobSpec{ID: id, ExecutorID: "node"}, State: storeprotocol.Finished}
			}
			j.rebuildActive()
			b.ReportAllocs()
			for b.Loop() {
				if _, err := j.Expire(b.Context()); err != nil {
					b.Fatal(err)
				}
				if _, err := j.ListReadyExecutors(b.Context(), storeprotocol.ReadyExecutorsRequest{CenterID: "center"}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
