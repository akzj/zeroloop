package centerprotocol

import (
	"net/http"
	"strconv"
	"time"
)

// Trace durations are nanoseconds. Zero means unobserved. RPCs include server
// processing and can overlap the job. Never sum these fields to infer elapsed time.
type ToolTrace struct {
	Model   time.Duration `json:"model,omitempty"`
	Queue   time.Duration `json:"queue,omitempty"`
	Tool    time.Duration `json:"tool,omitempty"`
	History RPCTrace      `json:"history,omitzero"`
	Lookup  RPCTrace      `json:"lookup,omitzero"`
	Seal    time.Duration `json:"seal,omitempty"`
	Submit  RPCTrace      `json:"submit,omitzero"`
	Control RPCTrace      `json:"control,omitzero"`
	Read    RPCTrace      `json:"read,omitzero"`
	Open    time.Duration `json:"open,omitempty"`
	Local   time.Duration `json:"local,omitempty"`
	Receipt time.Duration `json:"receipt,omitempty"`
}

type RPCTrace struct {
	Store  time.Duration `json:"store,omitempty"`
	Wait   time.Duration `json:"wait,omitempty"`
	Count  int           `json:"count"`
	Total  time.Duration `json:"total"`
	Out    time.Duration `json:"out,omitempty"`
	Server time.Duration `json:"server,omitempty"`
	Back   time.Duration `json:"back,omitempty"`
}

const TraceStore = "X-Zeroloop-Store-Ns"
const TraceWait = "X-Zeroloop-Wait-Ns"
const TraceReceived = "X-Zeroloop-Received-Us"
const TraceSent = "X-Zeroloop-Sent-Us"

type JobTrace struct {
	Queue    time.Duration `json:"queue,omitempty"`
	Ack      time.Duration `json:"ack,omitempty"`
	Finish   time.Duration `json:"finish,omitempty"`
	Executor ExecutorTrace `json:"executor,omitzero"`
}

type ExecutorTrace struct {
	Dispatch time.Duration `json:"dispatch,omitempty"`
	Prepare  time.Duration `json:"prepare,omitempty"`
	Execute  time.Duration `json:"execute,omitempty"`
	Seal     time.Duration `json:"seal,omitempty"`
	Upload   RPCTrace      `json:"upload,omitzero"`
	Return   time.Duration `json:"return,omitempty"`
}

// Observe accumulates one request including its response body.
func (dst *RPCTrace) Observe(start, end time.Time, h http.Header) {
	dst.Count++
	for name, field := range map[string]*time.Duration{TraceStore: &dst.Store, TraceWait: &dst.Wait} {
		if n, err := strconv.ParseInt(h.Get(name), 10, 64); err == nil && n > 0 && n <= int64(end.Sub(start)) {
			*field += time.Duration(n)
		}
	}
	dst.Total += end.Sub(start)
	received, e1 := strconv.ParseInt(h.Get(TraceReceived), 10, 64)
	sent, e2 := strconv.ParseInt(h.Get(TraceSent), 10, 64)
	// Omit the split for the whole group if any sample is missing or clocks disagree.
	if e1 != nil || e2 != nil || received < start.UnixMicro() || sent < received || sent > end.UnixMicro() || dst.Count > 1 && dst.Server == 0 {
		dst.Out, dst.Server, dst.Back = 0, 0, 0
		return
	}
	dst.Out += max(1, time.Duration(received-start.UnixMicro())*time.Microsecond)
	dst.Server += max(1, time.Duration(sent-received)*time.Microsecond)
	dst.Back += max(1, time.Duration(end.UnixMicro()-sent)*time.Microsecond)
}
