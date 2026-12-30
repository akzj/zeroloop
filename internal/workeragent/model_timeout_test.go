package workeragent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

type delayedResponse struct {
	headers time.Duration
	parts   []time.Duration
}

func (r delayedResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-time.After(r.headers):
	}
	reader, writer := io.Pipe()
	go func() {
		defer writer.Close()
		for _, d := range r.parts {
			select {
			case <-req.Context().Done():
				writer.CloseWithError(req.Context().Err())
				return
			case <-time.After(d):
			}
			if _, err := writer.Write([]byte("x")); err != nil {
				return
			}
		}
	}()
	return &http.Response{StatusCode: 200, Body: reader}, nil
}

func TestInferenceIdleTimeout(t *testing.T) {
	const idle = 5 * time.Minute
	for _, tc := range []struct {
		name     string
		response delayedResponse
		elapsed  time.Duration
		want     error
	}{
		{"slow first response", delayedResponse{headers: 181 * time.Second}, 181 * time.Second, nil},
		{"continued progress", delayedResponse{4 * time.Minute, []time.Duration{4 * time.Minute, 4 * time.Minute}}, 12 * time.Minute, nil},
		{"silent provider", delayedResponse{headers: 6 * time.Minute}, idle, context.DeadlineExceeded},
		{"stalled body", delayedResponse{time.Minute, []time.Duration{2 * time.Minute, 6 * time.Minute}}, 8 * time.Minute, context.DeadlineExceeded},
		{"cancel", delayedResponse{headers: time.Minute}, time.Second, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.want == context.Canceled {
					time.AfterFunc(time.Second, cancel)
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://fixture.invalid", nil)
				if err != nil {
					t.Fatal(err)
				}
				tr := boundedTransport{RoundTripper: tc.response, idleTimeout: idle}
				start := time.Now()
				res, err := tr.RoundTrip(req)
				if elapsed := time.Since(start); elapsed != tc.elapsed || !errors.Is(err, tc.want) {
					t.Fatalf("elapsed=%v err=%v", elapsed, err)
				}
				if tc.want == context.DeadlineExceeded && classifyModelError(err).code != centerprotocol.FailureModelTimeout {
					t.Fatal("idle timeout misclassified")
				}
				if err == nil {
					defer res.Body.Close()
					data, err := io.ReadAll(res.Body)
					if err != nil || len(data) != len(tc.response.parts) {
						t.Fatalf("incomplete response: %q, %v", data, err)
					}
				}
			})
		})
	}
}
