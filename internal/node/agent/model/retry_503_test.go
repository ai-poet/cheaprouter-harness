package model

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/clock"
)

func TestHTTP503HeartbeatReplay(t *testing.T) {
	const retryAfter = 45 * time.Second
	const persist = 30 * time.Second
	const stopAfter = time.Minute
	for _, mode := range []string{"recover", "stop", "exhaust"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
				defer cancel()
				success := fixture(t, "responses-text.sse")
				var sent []time.Duration
				start := time.Now()
				trip := pluginRoundTripper(func(req *http.Request) (*http.Response, error) {
					defer req.Body.Close()
					sent = append(sent, time.Since(start))
					if len(sent) <= 2 {
						return &http.Response{
							StatusCode: http.StatusServiceUnavailable,
							Header:     http.Header{"Content-Type": {"application/json"}, "Retry-After": {"45"}},
							Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Upstream rate limit exceeded, please retry later"}}`)),
						}, nil
					}
					body := io.NopCloser(bytes.NewReader(success))
					if len(sent) == 3 || mode == "exhaust" {
						body = heartbeatStream(req.Context())
						if mode == "stop" {
							time.AfterFunc(stopAfter, cancel)
						}
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}, nil
				})
				language := &sdkModel{
					config: transportConfig{Kind: "responses", Model: "fixture", Endpoint: "https://fixture.invalid"},
					client: &http.Client{Transport: responseTransport{base: trip, stall: stallTimeout}},
				}
				var attempts []Attempt
				err := Run(ctx, language, requestCall(t, "responses"), Main, clock.System{}, func(a Attempt) error {
					attempts = append(attempts, a)
					if a.Index < 2 {
						if a.Failure == nil || a.Failure.Kind != RateLimited || a.RetryDelay == nil || *a.RetryDelay != retryAfter {
							t.Errorf("503 observation: %+v", a)
						}
						time.Sleep(persist)
					}
					return nil
				}, nil, nil)
				if len(sent) < 3 || sent[0] != 0 || sent[1] != retryAfter || sent[2] != 2*retryAfter {
					t.Errorf("requests at %v, want first three at 0s, %s, %s", sent, retryAfter, 2*retryAfter)
				}
				failure := Classify(err)
				if mode == "stop" {
					if len(sent) != 3 || failure == nil || failure.Kind != Cancelled || failure.StreamStalled() ||
						failure.WaitExhausted || failure.Exhausted || time.Since(start) != 2*retryAfter+stopAfter {
						t.Fatalf("stop: requests=%v elapsed=%s failure=%+v", sent, time.Since(start), failure)
					}
					return
				}
				if len(sent) != 4 || len(attempts) != 4 {
					t.Fatalf("requests=%v observations=%d failure=%+v", sent, len(attempts), failure)
				}
				stalled := attempts[2]
				if stalled.FirstToken != nil || stalled.Failure == nil || stalled.Failure.Kind != Network ||
					stalled.Failure.streamIdle != stallTimeout || stalled.RetryDelay == nil ||
					sent[3]-sent[2] != stallTimeout+*stalled.RetryDelay {
					t.Fatalf("heartbeat-only replay did not spend a stall and back off: %+v", stalled)
				}
				switch mode {
				case "recover":
					if err != nil || attempts[3].FirstToken == nil {
						t.Fatalf("replay did not recover with model output: %v", err)
					}
				case "exhaust":
					// Persistence uses part of each Retry-After window, not extra
					// backoff. The final stall consumes just the remaining wait.
					remaining := retryWaitBudget - 2*(retryAfter-persist) - stallTimeout - *stalled.RetryDelay
					if failure == nil || failure.Kind != Network || !failure.WaitExhausted || failure.Exhausted ||
						failure.streamIdle != remaining || attempts[3].RetryDelay != nil ||
						time.Since(start) != retryWaitBudget+2*persist {
						t.Fatalf("exhaust: requests=%v elapsed=%s failure=%+v", sent, time.Since(start), failure)
					}
				}
			})
		})
	}
}

func heartbeatStream(ctx context.Context) io.ReadCloser {
	r, w := io.Pipe()
	stop := context.AfterFunc(ctx, func() { r.CloseWithError(ctx.Err()) })
	go func() {
		defer stop()
		defer w.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
				if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
					return
				}
			}
		}
	}()
	return r
}
