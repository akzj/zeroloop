package center

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPRouteAdapterPreservesPathSegmentsAndHEAD(t *testing.T) {
	router := newRouter()
	calls := 0
	getHTTP(router, "/v1/jobs/:id/details", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if got := r.PathValue("id"); got != "a+b/c%2F" {
			t.Errorf("job parameter = %q, want %q", got, "a+b/c%2F")
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest(method, "/v1/jobs/a+b%2Fc%252F/details", nil))
		if res.Code != http.StatusNoContent {
			t.Errorf("%s returned %d, want %d", method, res.Code, http.StatusNoContent)
		}
	}
	for _, path := range []string{"/v1/jobs/a+b/c%252F/details", "/v1/jobs/a+b%2Fc%252F/details/"} {
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != http.StatusNotFound {
			t.Errorf("%s returned %d, want %d", path, res.Code, http.StatusNotFound)
		}
	}
	if calls != 2 {
		t.Fatalf("handler called %d times, want 2", calls)
	}
}
