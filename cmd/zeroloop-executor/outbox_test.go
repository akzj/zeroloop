package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
)

func TestOutboxRetriesSameCiphertextAfterRestart(t *testing.T) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var uploads []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		uploads = append(uploads, string(data))
		if len(uploads) == 1 {
			http.Error(w, "fixture outage", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"logs_ref":"job-logs"}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	offer := centerexecutor.Offer{JobID: "job", DispatchID: "dispatch"}
	env, err := centersecret.SealEdge(centersecret.Scope{JobID: "job", Purpose: centersecret.FinalOutput}, []byte("fixture"), key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	first := resultOutbox{client: server.Client(), origin: server.URL, dir: dir}
	if err := first.save(offer, 130, true, false, env); err != nil {
		t.Fatal(err)
	}
	if _, err := uploadSealedLogs(t.Context(), first.client, first.origin, offer.JobID, env); err == nil {
		t.Fatal("expected interrupted upload")
	}
	reopened := resultOutbox{client: server.Client(), origin: server.URL, dir: dir}
	reported := false
	err = reopened.recover(t.Context(), func(got centerexecutor.Offer, result centerprotocol.Result) error {
		reported = true
		if got.JobID != offer.JobID || got.DispatchID != offer.DispatchID || got.ContentRef != offer.ContentRef || !result.Cancelled || result.ExitCode != 130 || result.LogsRef != "job-logs" {
			return errors.New("invalid resumed result")
		}
		return nil
	})
	if err != nil || !reported {
		t.Fatalf("recover: %v", err)
	}
	mu.Lock()
	if len(uploads) != 2 || uploads[0] != uploads[1] {
		t.Error("retry changed encrypted output")
	}
	mu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "job.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("acknowledged record still present: %v", err)
	}
}
