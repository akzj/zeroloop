package center

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/center/centeralert"
	"github.com/akzj/zeroloop/internal/centerpolicy"
)

func TestIPPolicyMiddlewareRecordsReject(t *testing.T) {
	dir := t.TempDir()
	alerts, err := centeralert.Open(filepath.Join(dir, "alerts.json"))
	if err != nil {
		t.Fatal(err)
	}
	policy := centerpolicy.IPPolicy{Rules: []centerpolicy.IPRule{
		{Prefix: netip.MustParsePrefix("127.0.0.1/32"), Action: centerpolicy.IPReject},
	}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewUnstartedServer(ipPolicyMiddleware(policy, alerts)(mux))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	res, err := http.Get(srv.URL + "/v1/session")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("reject status: %d", res.StatusCode)
	}
	rows, err := alerts.Recent(t.Context(), 10)
	if err != nil || len(rows) != 1 || rows[0].Action != centerpolicy.IPReject {
		t.Fatalf("alerts: %+v %v", rows, err)
	}
}

func TestIPPolicyMiddlewareEmptyRulesDoNotFlood(t *testing.T) {
	dir := t.TempDir()
	alerts, err := centeralert.Open(filepath.Join(dir, "alerts.json"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewUnstartedServer(ipPolicyMiddleware(centerpolicy.IPPolicy{}, alerts)(mux))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	defer srv.Close()
	res, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("status: %d", res.StatusCode)
	}
	rows, err := alerts.Recent(t.Context(), 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("empty rules should not record: %+v %v", rows, err)
	}
}
