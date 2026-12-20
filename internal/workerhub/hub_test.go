package workerhub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/remoteexec"
)

func TestWorkerIdentityAndAssignmentIsolation(t *testing.T) {
	const west = "fixture-token-west-aaaaaaaaaaaaaaaa"
	const east = "fixture-token-east-bbbbbbbbbbbbbbbb"
	t.Setenv("FIXTURE_WEST", west)
	t.Setenv("FIXTURE_EAST", east)
	h, err := New(map[string]WorkerConfig{
		"west": {TokenEnv: "FIXTURE_WEST", Tasks: []string{"status"}},
		"east": {TokenEnv: "FIXTURE_EAST", Tasks: []string{"status"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := h.Handler()
	request := func(id, action, token string, data any) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(data)
		r := httptest.NewRequest("POST", "/v1/workers/"+id+"/"+action, bytes.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	for _, token := range []string{"", east} {
		if got := request("west", "claim", token, nil).Code; got != http.StatusUnauthorized {
			t.Fatalf("claim with wrong identity: %d", got)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if got := h.Run(ctx, "west.unknown"); !strings.Contains(got.Error, "not registered") {
		t.Fatalf("unexpected unregistered result: %+v", got)
	}
	done := make(chan remoteexec.Result, 1)
	go func() { done <- h.Run(ctx, "west.status") }()
	w := request("west", "claim", west, nil)
	var a Assignment
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &a) != nil || a.ID == "" || a.Task != "status" {
		t.Fatalf("claim: HTTP %d %s", w.Code, w.Body)
	}
	exit := 17
	report := completion{ID: a.ID, Result: remoteexec.Result{Version: 1, ExitCode: &exit, Stdout: "ok"}}
	for _, check := range []struct {
		id, token string
		status    int
	}{
		{"west", east, http.StatusUnauthorized},
		{"east", east, http.StatusConflict},
		{"west", west, http.StatusNoContent},
		{"west", west, http.StatusConflict},
	} {
		if w := request(check.id, "result", check.token, report); w.Code != check.status {
			t.Fatalf("result to %s: got %d, want %d", check.id, w.Code, check.status)
		}
	}
	if got := <-done; got.Error != "" || got.Stdout != "ok" || got.ExitCode == nil || *got.ExitCode != exit {
		t.Fatalf("result: %+v", got)
	}
}

func TestWorkerCancellationDoesNotRequeueClaimedTask(t *testing.T) {
	const token = "fixture-token-aaaaaaaaaaaaaaaaaaaaaa"
	t.Setenv("FIXTURE_WORKER", token)
	h, err := New(map[string]WorkerConfig{"node": {TokenEnv: "FIXTURE_WORKER", Tasks: []string{"status"}}})
	if err != nil {
		t.Fatal(err)
	}
	ancestor, finish := context.WithTimeout(t.Context(), 3*time.Second)
	defer finish()
	queued, cancelQueued := context.WithTimeout(ancestor, 20*time.Millisecond)
	defer cancelQueued()
	if r := h.Run(queued, "node.status"); !strings.Contains(r.Error, "before dispatch") || r.ExitCode != nil {
		t.Fatalf("queued timeout: %+v", r)
	}
	active, cancelActive := context.WithCancel(ancestor)
	defer cancelActive()
	done := make(chan remoteexec.Result, 1)
	go func() { done <- h.Run(active, "node.status") }()
	mux := h.Handler()
	call := func(ctx context.Context, action, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, "POST", "/v1/workers/node/"+action, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	w := call(ancestor, "claim", "")
	var a Assignment
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &a) != nil {
		t.Fatalf("claim: %d %s", w.Code, w.Body)
	}
	cancelActive()
	if r := <-done; !strings.Contains(r.Error, "remote outcome unknown") || r.ExitCode != nil {
		t.Fatalf("active cancellation: %+v", r)
	}
	if w := call(ancestor, "result", `{"id":"`+a.ID+`","result":{"version":1,"exit_code":0}}`); w.Code != http.StatusConflict {
		t.Fatalf("late result: %d", w.Code)
	}
	poll, cancelPoll := context.WithTimeout(ancestor, 20*time.Millisecond)
	defer cancelPoll()
	if w := call(poll, "claim", ""); w.Code != http.StatusNoContent {
		t.Fatalf("canceled task requeued: %d %s", w.Code, w.Body)
	}
}
