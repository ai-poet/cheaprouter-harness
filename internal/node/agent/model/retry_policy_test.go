package model

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/cheapauth"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/clock"
	"github.com/ai-poet/cheaprouter-harness/internal/node/providers"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestRetryWaitBudgetIsSharedAcrossFailures(t *testing.T) {
	for _, purpose := range []Purpose{Main, SummaryPurpose} {
		for _, waits := range [][]int{{240, 240, 121}, {300, 300, 1}} {
			t.Run(fmt.Sprintf("%s/%v", purpose, waits), func(t *testing.T) {
				fake := &policyModel{}
				for index, seconds := range waits {
					status := 502
					if index == 1 {
						status = 429
					}
					fake.responses = append(fake.responses, []fantasy.StreamPart{{
						Type: fantasy.StreamPartTypeError,
						Error: &fantasy.ProviderError{StatusCode: status, Message: "busy",
							ResponseHeaders: map[string]string{"Retry-After": fmt.Sprint(seconds)}},
					}})
				}
				timer := &policyClock{}
				var attempts []Attempt
				err := Run(t.Context(), fake, fantasy.Call{}, purpose, timer, func(attempt Attempt) error {
					attempts = append(attempts, attempt)
					return nil
				}, nil, nil)
				failure := Classify(err)
				if failure == nil || !failure.WaitExhausted || failure.Exhausted || failure.Kind != Unavailable {
					t.Fatalf("the shared wait budget lost its cause: %+v", failure)
				}
				if fake.calls != 3 || len(timer.delays) != 2 || len(attempts) != 3 || attempts[2].RetryDelay != nil {
					t.Fatalf("a wait beyond the budget was shortened or retried: calls=%d waits=%v attempts=%+v", fake.calls, timer.delays, attempts)
				}
				for index, delay := range timer.delays {
					if delay != time.Duration(waits[index])*time.Second || attempts[index].RetryDelay == nil || *attempts[index].RetryDelay != delay {
						t.Fatalf("provider minimum above the local cap changed: waits=%v", timer.delays)
					}
				}
			})
		}
	}
}

func TestRetryHintMinimum(t *testing.T) {
	now := time.Date(2037, time.October, 21, 7, 28, 0, 0, time.UTC)
	for _, sample := range []struct {
		name    string
		headers []string
		millis  *uint64
		want    time.Duration
	}{
		{"all sources", []string{" 4 ", now.Add(11 * time.Second).Format(http.TimeFormat)}, retryMilliseconds(9000), 11 * time.Second},
		{"adapter is longest", []string{"4", now.Add(11 * time.Second).Format(http.TimeFormat)}, retryMilliseconds(12000), 12 * time.Second},
		{"ignore invalid and past", []string{"", "-3", "1.5", "invalid", now.Add(-time.Hour).Format(http.TimeFormat)}, nil, 0},
		{"overflow seconds", []string{"18446744073709551616"}, nil, time.Duration(1<<63 - 1)},
		{"overflow duration", []string{"18446744073709551615"}, nil, time.Duration(1<<63 - 1)},
		{"overflow milliseconds", nil, retryMilliseconds(^uint64(0)), time.Duration(1<<63 - 1)},
	} {
		t.Run(sample.name, func(t *testing.T) {
			failure := &Failure{Kind: Unavailable, retryAfter: sample.headers, retryAfterMs: sample.millis}
			if got := retryHint(failure, now); got != sample.want {
				t.Fatalf("retry minimum=%v, want %v", got, sample.want)
			}
		})
	}
}

func retryMilliseconds(value uint64) *uint64 { return &value }

func TestBadRequestRetryBudget(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, body string
		recover    bool
	}{
		{"generic rejection", `{"error":{"message":"Bad Request"}}`, false},
		{"upstream timeout", `{"error":{"code":"upstream_stream_timeout","message":"Bad Request"}}`, true},
		{"upstream interruption", `{"error":{"message":"Upstream response stream was interrupted"}}`, true},
		{"HTTP/2 interruption", `{"error":{"message":"UPSTREAM http/2 STREAM failed"}}`, true},
		{"HTTP/2 in user input", `{"error":{"message":"Invalid option"},"input":"Upstream HTTP/2 stream failed"}`, false},
		{"quoted diagnostic", `{"error":{"message":"Invalid option: Upstream HTTP/2 stream failed"}}`, false},
		{"invalid argument", `{"error":{"message":"Invalid option"}}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			part := fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: &fantasy.ProviderError{StatusCode: http.StatusBadRequest, ResponseBody: []byte(tt.body)}}
			fake := &policyModel{responses: [][]fantasy.StreamPart{{part}, {part}, {textPart("ok"), finishPart()}}}
			err := Run(t.Context(), fake, fantasy.Call{}, Main, &policyClock{}, nil, nil, nil)
			if tt.recover {
				if err != nil || fake.calls != 3 {
					t.Fatalf("calls=%d err=%v", fake.calls, err)
				}
			} else if err == nil || fake.calls != 2 || Classify(err).Kind != InvalidRequest {
				t.Fatalf("calls=%d err=%v", fake.calls, err)
			}
		})
	}
}

func TestNativeCompactionRetryBudget(t *testing.T) {
	t.Parallel()
	failure := func(status int, body string) []fantasy.StreamPart {
		return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeError, Error: &fantasy.ProviderError{StatusCode: status, Message: "failed", ResponseBody: []byte(body)}}}
	}
	overloaded := failure(529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	gateway := failure(502, `{"error":{"message":"Upstream request failed"}}`)
	balance := failure(402, `{"error":{"code":"insufficient_balance","message":"Insufficient balance"}}`)
	forbidden := failure(403, `{"error":{"message":"Forbidden"}}`)
	repeat := func(parts []fantasy.StreamPart, count int) [][]fantasy.StreamPart {
		var out [][]fantasy.StreamPart
		for range count {
			out = append(out, parts)
		}
		return out
	}
	for _, row := range []struct {
		name      string
		responses [][]fantasy.StreamPart
		calls     int
		kind      FailureKind
	}{
		{"a provider error is resent once", [][]fantasy.StreamPart{gateway, gateway, gateway}, 2, Unavailable},
		{"a provider error after overload is still resent once", [][]fantasy.StreamPart{overloaded, gateway, gateway, gateway}, 3, Unavailable},
		{"a spent balance retains its diagnosis after the HTTP resend", [][]fantasy.StreamPart{balance, balance}, 2, Quota},
		{"a refused account waits as other requests do", repeat(forbidden, MainRetries+1), MainRetries + 1, Authentication},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := &policyModel{responses: row.responses}
			err := Run(t.Context(), fake, fantasy.Call{}, NativePurpose, &policyClock{}, nil, nil, nil)
			if failure := Classify(err); fake.calls != row.calls || failure.Kind != row.kind || failure.Exhausted != (row.kind != Quota) {
				t.Fatalf("calls=%d failure=%+v", fake.calls, failure)
			}
		})
	}
}

func TestEmptyAndTransportFailuresShareRecovery(t *testing.T) {
	t.Parallel()
	busy := func(seconds int) []fantasy.StreamPart {
		return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeError, Error: &fantasy.ProviderError{
			StatusCode: http.StatusBadGateway, ResponseHeaders: map[string]string{"Retry-After": fmt.Sprint(seconds)},
		}}}
	}
	empty := []fantasy.StreamPart{textPart(" "), finishPart()}
	filtered := finishPart()
	filtered.FinishReason = fantasy.FinishReasonContentFilter
	limit := finishPart()
	limit.FinishReason = fantasy.FinishReasonLength
	attempts := make([][]fantasy.StreamPart, MainRetries+1)
	for i := range attempts {
		attempts[i] = []fantasy.StreamPart{errorPart(Network)}
	}
	attempts[2], attempts[8], attempts[MainRetries] = empty, empty, empty
	for _, test := range []struct {
		name                             string
		parts                            [][]fantasy.StreamPart
		failed, attemptsSpent, waitSpent bool
	}{
		{"shared attempts", attempts, true, true, false},
		{"shared wait", [][]fantasy.StreamPart{busy(300), empty, busy(300)}, true, false, true},
		{"empty ceiling", [][]fantasy.StreamPart{empty, busy(1), empty, empty, empty}, true, true, false},
		{"filtered", [][]fantasy.StreamPart{{filtered}}, true, false, false},
		{"length", [][]fantasy.StreamPart{{limit}}, false, false, false},
		{"recovered", [][]fantasy.StreamPart{busy(1), empty, {textPart("Ready"), finishPart()}}, false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &policyModel{responses: test.parts}
			var resets int
			var text, id string
			var seen []RequestObservation
			ctx := WithRequestObserver(t.Context(), func(r RequestObservation) { seen = append(seen, r) })
			err := RunWithRecovery(ctx, fake, fantasy.Call{}, Main, &policyClock{}, func(a Attempt) error {
				if id == "" {
					id = a.RequestID
				}
				if id == "" || id != a.RequestID || a.Index != uint64(resets) {
					t.Fatalf("lost request identity: %+v", a)
				}
				return nil
			}, func(part fantasy.StreamPart) bool { text += part.Delta; return true }, StreamRecovery{
				Reset: func() { text = ""; resets++ },
				Empty: func() bool { return text == "" || text == " " },
			})
			failure := Classify(err)
			if (failure != nil) != test.failed || failure != nil && (failure.Exhausted != test.attemptsSpent || failure.WaitExhausted != test.waitSpent) ||
				fake.calls != len(test.parts) || resets != fake.calls-1 {
				t.Fatalf("calls=%d resets=%d failure=%+v", fake.calls, resets, failure)
			}
			if test.failed || resets > 0 {
				if len(seen) != 1 || seen[0].Attempts != uint64(fake.calls) || (seen[0].Outcome == RequestFailed) != test.failed {
					t.Fatalf("unexpected observations: %+v", seen)
				}
			} else if len(seen) > 0 {
				t.Fatalf("length stop incorrectly retried: %+v", seen)
			}
		})
	}
}

func TestRefreshAccountAfterCooldown(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"renewed", "cancelled", "unchanged", "API key", "expired origin"} {
		t.Run(name, func(t *testing.T) {
			timer, slots := &policyClock{}, NewCooldowns()
			ctx, cancel := context.WithCancel(WithCooldown(t.Context(), slots, "test"))
			defer cancel()
			key, next := protocol.NewSecret("original"), protocol.NewSecret("renewed")
			binding := Binding{Secret: &key}
			binding.Provider.Authentication = protocol.AuthenticationCopilot
			binding.Provider.Endpoint = "https://example.test"
			if name == "API key" {
				binding.Provider.Authentication = protocol.AuthenticationApiKey
			}
			success := []fantasy.StreamPart{textPart("ready"), finishPart()}
			original := &policyModel{responses: [][]fantasy.StreamPart{success}}
			fresh := &policyModel{responses: [][]fantasy.StreamPart{success}}
			if name == "expired origin" {
				original.responses[0] = []fantasy.StreamPart{{Type: fantasy.StreamPartTypeError, Error: &fantasy.ProviderError{StatusCode: statusOriginTimeout}}}
			} else {
				slots.Observe("test", timer.Now().Add(time.Second), timer.Now())
			}
			refreshes, builds := 0, 0
			ctx = WithAccountRefresh(ctx, binding, func(context.Context) (Binding, error) {
				refreshes++
				if slots.InFlight("test") != 0 || len(timer.delays) == 0 {
					t.Fatal("account lookup ran inside the slot or before backoff")
				}
				if name == "cancelled" {
					cancel()
					return Binding{}, context.Canceled
				}
				if name == "expired origin" {
					timer.now = timer.now.Add(retryWaitBudget)
				}
				if name == "unchanged" {
					return binding, nil
				}
				return Binding{Secret: &next}, nil
			}, func(_ context.Context, b Binding) (fantasy.LanguageModel, error) {
				builds++
				if b.Provider.Endpoint != binding.Provider.Endpoint || b.Secret != &next {
					t.Fatal("lost captured provider or renewed secret")
				}
				return fresh, nil
			})
			err := Run(ctx, original, fantasy.Call{}, Main, timer, nil, nil, nil)
			if slots.InFlight("test") != 0 {
				t.Fatal("leaked concurrency slot")
			}
			switch name {
			case "expired origin":
				if err == nil || !Classify(err).WaitExhausted || fresh.calls != 0 || original.calls != 1 {
					t.Fatalf("late request dispatched: err=%v calls=%d/%d", err, original.calls, fresh.calls)
				}
			case "cancelled":
				if err == nil || Classify(err).Kind != Cancelled || fresh.calls+original.calls+builds != 0 {
					t.Fatalf("unexpected calls after cancellation: %v", err)
				}
			case "renewed":
				if err != nil || original.calls != 0 || fresh.calls != 1 || refreshes != 1 || builds != 1 {
					t.Fatalf("renewal failed: err=%v calls=%d/%d refresh=%d builds=%d", err, original.calls, fresh.calls, refreshes, builds)
				}
			default:
				if err != nil || original.calls != 1 || builds != 0 || (refreshes == 0) != (name == "API key") {
					t.Fatalf("unexpected transport change: err=%v refresh=%d builds=%d", err, refreshes, builds)
				}
			}
		})
	}
}

func TestCredentialCooldownFollowsRenewedAccount(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"same secret", "new secret"} {
		t.Run(name, func(t *testing.T) {
			timer, slots := &policyClock{}, NewCooldowns()
			node := protocol.NodeID{1}
			refA := protocol.CredentialRef{Node: node, ID: protocol.NewCredentialID()}
			refB := protocol.CredentialRef{Node: node, ID: protocol.NewCredentialID()}
			secret, renewed := protocol.NewSecret("token-a"), protocol.NewSecret("token-a")
			if name == "new secret" {
				renewed = protocol.NewSecret("token-b")
			}
			binding := Binding{Secret: &secret}
			binding.Provider.Authentication = protocol.AuthenticationCopilot
			binding.Provider.Endpoint = "https://example.test"
			binding.Config.Credential = &refA
			fresh := binding
			fresh.Secret, fresh.Config.Credential = &renewed, &refB
			keyA, keyB := CredentialCooldownKey(binding), CredentialCooldownKey(fresh)
			if keyA == keyB {
				t.Fatalf("credential references share key %q", keyA)
			}
			start := timer.Now()
			// A's window forces a wait, hence a lookup, before the first dispatch.
			slots.Observe(keyA, start.Add(time.Second), start)
			slots.Observe(keyB, start.Add(5*time.Second), start)
			untilB, _ := slots.Until(keyB, start)

			original := &policyModel{responses: [][]fantasy.StreamPart{{textPart("stale"), finishPart()}}}
			renewedModel := &policyModel{responses: [][]fantasy.StreamPart{
				{errorPart(RateLimited)},
				{textPart("ready"), finishPart()},
			}}
			renewedModel.onCall = func(index int) {
				if slots.InFlight(keyB) != 1 || slots.InFlight(keyA) != 0 {
					t.Errorf("attempt %d slots: A=%d B=%d", index, slots.InFlight(keyA), slots.InFlight(keyB))
				}
				if index == 0 && timer.Now().Before(untilB) {
					t.Errorf("renewed credential dispatched inside its cooldown")
				}
			}
			builds := 0
			ctx := WithCooldown(t.Context(), slots, keyA)
			ctx = WithAccountRefresh(ctx, binding, func(context.Context) (Binding, error) {
				return fresh, nil
			}, func(_ context.Context, b Binding) (fantasy.LanguageModel, error) {
				builds++
				if b.Config.Credential == nil || *b.Config.Credential != refB || b.Secret == nil || *b.Secret != renewed {
					t.Fatal("build did not receive the renewed credential")
				}
				return renewedModel, nil
			})
			throttled := false
			observe := func(attempt Attempt) error {
				if attempt.Failure == nil || attempt.Failure.Kind != RateLimited {
					return nil
				}
				now := timer.Now()
				_, activeA := slots.Until(keyA, now)
				_, activeB := slots.Until(keyB, now)
				throttled = activeB && !activeA
				return nil
			}
			if err := Run(ctx, original, fantasy.Call{}, Main, timer, observe, nil, nil); err != nil {
				t.Fatal(err)
			}
			if !throttled {
				t.Fatal("429 on the renewed credential was not recorded on its key alone")
			}
			if original.calls != 0 || renewedModel.calls != 2 || builds != 1 {
				t.Fatalf("calls=%d/%d builds=%d", original.calls, renewedModel.calls, builds)
			}
			if slots.InFlight(keyA) != 0 || slots.InFlight(keyB) != 0 {
				t.Fatal("leaked concurrency slot")
			}
		})
	}
}

func TestStreamIdleAndCheapRouterRecovery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gateway := cheapauth.Gateway{
			BaseURL:  "https://cheaprouter.test/v1/",
			LaneKeys: map[string]string{cheapauth.LaneCodex: "lane-secret"},
			Lanes: []cheapauth.GatewayLane{{
				Lane:   cheapauth.LaneCodex,
				Group:  cheapauth.Group{ID: 1, Platform: "openai"},
				Models: []cheapauth.Model{{ID: "gpt-test", ContextWindow: 128000}},
			}},
		}
		routes, err := providers.CheapRouterProviders(gateway)
		if err != nil || len(routes) != 1 {
			t.Fatalf("routes=%d err=%v", len(routes), err)
		}
		config := protocol.DefaultSessionConfig()
		config.Provider, config.Model = routes[0].Provider.ID, "gpt-test"
		config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionAsk
		binding, err := Capture(routes[0].Provider, config, routes[0].Secret, protocol.NewSessionID())
		if err != nil {
			t.Fatal(err)
		}
		lm, err := New(t.Context(), binding)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		lm.(*sdkModel).client.Transport = responseTransport{stall: stallTimeout, base: pluginRoundTripper(func(req *http.Request) (*http.Response, error) {
			calls++
			switch calls {
			case 1:
				// Mid-stream stall: emit one delta then hang past WithStreamIdle.
				reader, writer := io.Pipe()
				context.AfterFunc(req.Context(), func() { _ = writer.CloseWithError(req.Context().Err()) })
				go func() {
					_, _ = writer.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"item_id\":\"m1\",\"delta\":\"partial\"}\n\n"))
				}()
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
			case 2:
				// Completed empty response triggers empty recovery without refresh.
				empty := "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"id\":\"r2\",\"output\":[]}}\n\n"
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(empty))}, nil
			default:
				ok := "data: {\"type\":\"response.output_text.delta\",\"item_id\":\"m3\",\"delta\":\"recovered\"}\n\n" +
					"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"id\":\"r3\",\"output\":[{\"type\":\"message\",\"id\":\"m3\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"recovered\"}]}]}}\n\n"
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(ok))}, nil
			}
		})}
		refreshed := false
		ctx := WithStreamIdle(t.Context(), 2*time.Second)
		ctx = WithAccountRefresh(ctx, binding, func(context.Context) (Binding, error) {
			refreshed = true
			return binding, nil
		}, New)
		msg := canonical.NewRecord(protocol.NewTurnID(), "message", canonical.NewMessage(canonical.User, canonical.Text(0, "Hello")), time.Time{})
		call, err := BuildCall(binding, Request{Records: []canonical.Record{msg}})
		if err != nil {
			t.Fatal(err)
		}
		var text string
		var attempts []Attempt
		err = RunWithRecovery(ctx, lm, call, Main, clock.System{}, func(a Attempt) error {
			attempts = append(attempts, a)
			return nil
		}, func(part fantasy.StreamPart) bool {
			if part.Type == fantasy.StreamPartTypeTextDelta {
				text += part.Delta
			}
			return true
		}, StreamRecovery{
			Reset: func() { text = "" },
			Empty: func() bool { return text == "" },
		})
		if err != nil || refreshed || calls != 3 || text != "recovered" || len(attempts) != 3 {
			t.Fatalf("err=%v refreshed=%v calls=%d text=%q attempts=%d", err, refreshed, calls, text, len(attempts))
		}
		if !attempts[0].Failure.StreamStalled() || !attempts[1].Failure.EmptyResponse {
			t.Fatalf("unexpected failure sequence: %+v / %+v", attempts[0].Failure, attempts[1].Failure)
		}
	})
}

func TestUpstreamHTTP2Diagnostics(t *testing.T) {
	t.Parallel()
	const diagnostic = "Upstream HTTP/2 stream failed"
	for _, err := range []error{
		errors.New(diagnostic),
		&fantasy.ProviderError{StatusCode: 200, Message: diagnostic},
		&fantasy.ProviderError{StatusCode: 400, ResponseBody: []byte("  upstream HTTP/2 STREAM FAILED\n")},
		&fantasy.ProviderError{StatusCode: 200, ResponseBody: []byte(`{"error":{"code":"unavailable","message":"Upstream HTTP/2 stream failed"}}`)},
	} {
		f := Classify(err)
		if f.Kind != Unavailable || !f.Retryable() || f.UpstreamClass() != UpstreamErrorStreamInterrupted || http2ProtocolFailure(err) {
			t.Fatalf("wrong upstream recovery for %v: %+v", err, f)
		}
	}
	for _, tc := range []struct {
		err  error
		want FailureKind
	}{
		{&fantasy.ProviderError{StatusCode: 200, Message: diagnostic, Cause: context.Canceled}, Cancelled},
		{&fantasy.ProviderError{StatusCode: 401, Message: diagnostic}, Authentication},
		{&fantasy.ProviderError{StatusCode: 422, Message: diagnostic}, InvalidRequest},
		{&fantasy.ProviderError{StatusCode: 400, Message: diagnostic, ResponseBody: []byte(`{"error":{"message":"invalid argument"}}`)}, InvalidRequest},
		{&Failure{Kind: InvalidRequest, Message: diagnostic}, InvalidRequest},
	} {
		if f := Classify(tc.err); f.Kind != tc.want || f.Retryable() || f.UpstreamClass() == UpstreamErrorStreamInterrupted {
			t.Fatalf("upstream message overrode a terminal failure: %+v", f)
		}
	}
}
