package workeragent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/pkg/engine"
)

type liveFixture struct{ finalOutputFixture }

func (liveFixture) OpenSnapshot(_ context.Context, _ keyservice.Job, env centersecret.Envelope) ([]byte, error) {
	return env.Ciphertext, nil
}

func TestFollowJobOutput(t *testing.T) {
	const initial = "progress\nER"
	const partial = "progress\nERROR 中文\nwork\nER"
	const completed = partial + "ROR second\nERROR last"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q toolRequest
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		data := initial
		state := centerprotocol.Accepted
		switch n {
		case 1, 2:
		case 3:
			if q.WaitMS <= 0 || q.AfterBytes != len(initial) || q.AfterState != state {
				t.Errorf("expected long wait from original snapshot: %+v", q.JobWait)
			}
			data = partial
		case 4:
			data = partial
		case 5, 6:
			data = completed
			state = centerprotocol.Finished
		case 7:
			data = "replaced\n"
		default:
			t.Errorf("unexpected extra poll %d", n)
			w.WriteHeader(400)
			return
		}
		resp := centerprotocol.JobRead{Job: centerprotocol.Job{Spec: centerprotocol.JobSpec{ID: "job", ExecutorID: "node-a"}, State: state, OutputBytes: len(data)}, Output: &centersecret.Envelope{Ciphertext: []byte(data)}}
		if state == centerprotocol.Finished {
			resp.Job.Result.LogsRef = "final"
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	tool := agentTools{jobs: &JobClient{KeyService: liveFixture{finalOutputFixture{data: []byte(completed)}}}, control: &toolClient{http: srv.Client(), base: srv.URL}}
	read := func(cursor string, seconds int) (followResult, error) {
		args := map[string]any{"intent": "Follow logs", "mode": "follow", "executor_id": "node-a", "job_id": "job", "pattern": "^ERROR", "regex": true, "limit": 1, "cursor": cursor, "timeout_sec": seconds}
		payload, _ := json.Marshal(args)
		d := engine.Delivery{ID: "delivery", SourceEventID: "source", Message: engine.Message{ToolName: centerprotocol.ToolQueryJobOutput, Payload: payload}}
		value, err := tool.runTool(t.Context(), engine.AgentRef{WorkspaceID: "ws", AgentID: "agent"}, d)
		if err != nil {
			return followResult{}, err
		}
		return value.(followResult), nil
	}
	a, err := read("", 0)
	if err != nil || a.NextOffset != len("progress\n") || len(a.Lines) != 0 || a.NextCursor == "" || a.StopWaiting {
		t.Fatalf("unmatched: %+v %v", a, err)
	}
	b, err := read(a.NextCursor, 2)
	if err != nil || len(b.Lines) != 1 || b.Lines[0].Text != "ERROR 中文" || b.Lines[0].Line != 2 || b.NextOffset != len(partial)-2 {
		t.Fatalf("cross-snapshot match: %+v %v", b, err)
	}
	c, err := read(b.NextCursor, 0)
	if err != nil || len(c.Lines) != 0 || c.NextCursor != b.NextCursor {
		t.Fatalf("duplicate: %+v %v", c, err)
	}
	d, err := read(c.NextCursor, 2)
	if err != nil || len(d.Lines) != 1 || d.Lines[0].Text != "ERROR second" || d.EOF || !d.StopWaiting || d.NextCursor == "" {
		t.Fatalf("final page: %+v %v", d, err)
	}
	e, err := read(d.NextCursor, 0)
	if err != nil || len(e.Lines) != 1 || e.Lines[0].Text != "ERROR last" || !e.EOF || e.NextCursor != "" {
		t.Fatalf("last line: %+v %v", e, err)
	}
	if _, err = read(b.NextCursor, 0); !errors.Is(err, errToolInput) {
		t.Fatalf("prefix replaced: %v", err)
	}
}
