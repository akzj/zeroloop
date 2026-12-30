package center

import (
	"net/http"
	"strconv"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeclient"
)

// Capture the boundaries of the handler, including authorization and Store RPCs.
func timedToolHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(centerprotocol.TraceReceived, strconv.FormatInt(time.Now().UnixMicro(), 10))
		ctx, total := storeclient.TraceElapsed(r.Context())
		next.ServeHTTP(&toolResponse{ResponseWriter: w, storeElapsed: total}, r.WithContext(ctx))
	})
}

type toolResponse struct {
	http.ResponseWriter
	started      bool
	storeElapsed func() time.Duration
}

func (w *toolResponse) WriteHeader(code int) {
	if w.started {
		return
	}
	w.started = true
	w.Header().Set(centerprotocol.TraceStore, strconv.FormatInt(int64(w.storeElapsed()), 10))
	w.Header().Set(centerprotocol.TraceSent, strconv.FormatInt(time.Now().UnixMicro(), 10))
	w.ResponseWriter.WriteHeader(code)
}
func (w *toolResponse) Write(p []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}
