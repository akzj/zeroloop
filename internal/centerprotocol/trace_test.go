package centerprotocol

import (
	"net/http"
	"testing"
	"time"
)

func TestTraceRoundTripAndSkew(t *testing.T) {
	var rpc RPCTrace
	start := time.UnixMicro(1000)
	end := time.UnixMicro(5000)
	h := http.Header{}
	h.Set(TraceReceived, "2000")
	h.Set(TraceSent, "4000")
	for range 2 {
		rpc.Observe(start, end, h)
	}
	if rpc.Count != 2 || rpc.Total != 8*time.Millisecond || rpc.Out != 2*time.Millisecond || rpc.Server != 4*time.Millisecond || rpc.Back != 2*time.Millisecond {
		t.Fatal(rpc)
	}
	h.Set(TraceSent, "5001")
	rpc.Observe(start, end, h)
	rpc.Observe(start, end, nil)
	if rpc.Count != 4 || rpc.Total != 16*time.Millisecond || rpc.Out != 0 || rpc.Server != 0 || rpc.Back != 0 {
		t.Fatal(rpc)
	}
}
