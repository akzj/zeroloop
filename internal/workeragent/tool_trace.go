package workeragent

import (
	"context"
	"net/http"

	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

// One collector per delivery. Calls within a delivery are sequential.
type toolTraceKey struct{}
type lookupKey struct{}

func traceFor(ctx context.Context) *centerprotocol.ToolTrace {
	tr, _ := ctx.Value(toolTraceKey{}).(*centerprotocol.ToolTrace)
	return tr
}

func traceRPC(ctx context.Context, action string, start time.Time, res *http.Response) {
	tr := traceFor(ctx)
	if tr == nil {
		return
	}
	dst := &tr.Control
	switch action {
	case "history":
		dst = &tr.History
	case "submit":
		dst = &tr.Submit
	case centerprotocol.ToolReadJob:
		dst = &tr.Read
		if ctx.Value(lookupKey{}) != nil {
			dst = &tr.Lookup
		}
	}
	var headers http.Header
	if res != nil {
		headers = res.Header
	}
	dst.Observe(start, time.Now(), headers)
}
