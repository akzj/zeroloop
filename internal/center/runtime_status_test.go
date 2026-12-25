package center

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/akzj/zeroloop/internal/storeclient"
)

func TestStatusWithoutBusMetrics(t *testing.T) {
	st := storeclient.NewClient(t.TempDir() + "/absent.sock")
	defer st.CloseIdleConnections()
	hub := newEventHub(st)
	_, stop := hub.subscribeExecutor("node")
	defer stop()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	runtimeStatus(st, hub, "center")(w, req)
	var snapshot struct {
		Bus     json.RawMessage                 `json:"event_bus"`
		Center  liveStats                       `json:"center"`
		Metrics map[string]storeclient.RPCStats `json:"store_rpc"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil || w.Code != 200 || string(snapshot.Bus) != "null" || snapshot.Center.Executors != 1 || snapshot.Metrics["event-stats"].Errors != 1 {
		t.Fatalf("status %v %s", err, w.Body)
	}
	for code, handler := range map[int]http.HandlerFunc{200: health(nil), 503: health(st.Ready)} {
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != code || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("health %+v", w)
		}
	}
}
