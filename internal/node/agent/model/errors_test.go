package model

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestFailureRetryHints(t *testing.T) {
	for _, test := range []struct {
		name       string
		status     int
		code       string
		kind       FailureKind
		overloaded bool
	}{
		{"rate limit", 429, "", RateLimited, true},
		{"stream rate limit", 200, "rate_limit_error", RateLimited, true},
		{"service unavailable", 503, "", Unavailable, false},
		{"service overloaded", 503, "overloaded_error", Unavailable, true},
		{"overload status", 529, "", Unavailable, true},
		{"overload code", 200, "overloaded_error", Unavailable, true},
		{"busy code", 200, "server_busy", Unavailable, true},
		{"timeout", 408, "", Unavailable, false},
		{"server error", 500, "", Unavailable, false},
		{"bad gateway", 502, "", Unavailable, false},
		{"gateway timeout", 504, "", Unavailable, false},
		{"quota before rate limit", 429, "insufficient_quota", Quota, false},
		{"quota before overload status", 529, "insufficient_quota", Quota, false},
		{"forbidden before overload code", 403, "overloaded_error", Authentication, false},
		{"authentication before overload code", 401, "overloaded_error", Authentication, false},
		{"context before overload status", 529, "context_length_exceeded", ContextOverflow, false},
		{"invalid request", 400, "invalid_request", InvalidRequest, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"error": map[string]any{"code": test.code, "message": "request failed"}})
			if err != nil {
				t.Fatal(err)
			}
			failure := Classify(&fantasy.ProviderError{StatusCode: test.status, ResponseBody: body,
				ResponseHeaders: map[string]string{"rEtRy-AfTeR": "7", "Retry-After": "Wed, 21 Oct 2037 07:28:00 GMT", "X-Private": "not retry advice"}})
			if failure.Kind != test.kind || failure.overloaded != test.overloaded {
				t.Fatalf("classification: kind=%s overloaded=%t", failure.Kind, failure.overloaded)
			}
			if !slices.Equal(failure.retryAfter, []string{"Wed, 21 Oct 2037 07:28:00 GMT", "7"}) {
				t.Fatal("case-insensitive raw retry advice was lost or unrelated headers were retained")
			}
			if !failure.Retryable() && failure.overloaded {
				t.Fatal("retry advice made a permanent failure overloaded")
			}
		})
	}
	for _, status := range []int{200, 500, 503} {
		t.Run(fmt.Sprintf("overload type alongside a generic error code HTTP%d", status), func(t *testing.T) {
			failure := Classify(&fantasy.ProviderError{StatusCode: status, ResponseBody: []byte(`{"error":{"code":"api_error","type":"overloaded_error","message":"busy"}}`)})
			if failure.Kind != Unavailable || !failure.overloaded {
				t.Fatal("the primary error code hid explicit overload advice")
			}
		})
	}
}

func TestExhaustedProviderAccountPoolDoesNotRetry(t *testing.T) {
	failure := Classify(&fantasy.ProviderError{
		StatusCode:   502,
		ResponseBody: []byte(`{"error":{"code":"server_error","message":"All available accounts exhausted"}}`),
	})
	if failure.Kind != Quota || failure.Retryable() || failure.overloaded {
		t.Fatalf("exhausted provider pool classification: kind=%s retryable=%t overloaded=%t", failure.Kind, failure.Retryable(), failure.overloaded)
	}
}

func TestClassifyBalanceAndPermissionByAnyCode(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		status    int
		body      string
		kind      FailureKind
		retryable bool
		reason    protocol.ModelFailure
	}{
		{"403 insufficient balance message", 403, `{"error":{"message":"insufficient balance"}}`, Authentication, true, protocol.ModelFailureRequest},
		{"403 insufficient balance code", 403, `{"error":{"code":"insufficient_balance","message":"request denied"}}`, Quota, false, protocol.ModelFailureQuota},
		{"403 localized message", 403, `{"error":{"message":"账户余额不足"}}`, Authentication, true, protocol.ModelFailureRequest},
		{"402 payment required", 402, `{"error":{"message":"Payment Required"}}`, Quota, false, protocol.ModelFailureQuota},
		{"stream rate limit quota", 200, `{"error":{"code":"rate_limit_exceeded","message":"request quota per minute reached"}}`, RateLimited, true, protocol.ModelFailureRateLimited},
		{"403 permission", 403, `{"error":{"code":"permission_denied","message":"You do not have access to this model"}}`, Authentication, true, protocol.ModelFailureRequest},
		{"403 invalid key with balance text", 403, `{"error":{"code":"invalid_api_key","message":"insufficient balance"}}`, Authentication, false, protocol.ModelFailureUnauthorized},
		{"401", 401, `{"error":{"message":"Unauthorized"}}`, Authentication, false, protocol.ModelFailureUnauthorized},
		{"401 quota text", 401, `{"error":{"message":"no quota for this key"}}`, Authentication, false, protocol.ModelFailureUnauthorized},
		{"invalid key code", 400, `{"error":{"code":"invalid_api_key","message":"Incorrect API key"}}`, Authentication, false, protocol.ModelFailureUnauthorized},
		{"balance type behind a generic code", 400, `{"error":{"code":"api_error","type":"insufficient_quota","message":"Quota exceeded"}}`, Quota, false, protocol.ModelFailureQuota},
		{"invalid key type behind a status code", 403, `{"error":{"code":"403","type":"invalid_api_key","message":"Invalid key"}}`, Authentication, false, protocol.ModelFailureUnauthorized},
		{"403 authentication error", 403, `{"error":{"type":"authentication_error","message":"Invalid credentials"}}`, Authentication, false, protocol.ModelFailureUnauthorized},
		{"403 unauthorized code", 403, `{"error":{"code":"unauthorized","message":"Unauthorized"}}`, Authentication, false, protocol.ModelFailureUnauthorized},
		{"403 Bedrock access denied", 403, `{"type":"AccessDeniedException","message":"You don't have access to the model"}`, Authentication, false, protocol.ModelFailureUnauthorized},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure := Classify(&fantasy.ProviderError{StatusCode: test.status, ResponseBody: []byte(test.body)})
			if failure.Kind != test.kind || failure.Retryable() != test.retryable || failure.overloaded != (test.kind == RateLimited) {
				t.Fatalf("classification: kind=%s retryable=%t overloaded=%t", failure.Kind, failure.Retryable(), failure.overloaded)
			}
			fault := Fault(failure)
			if fault.Details == nil || fault.Details.Kind != "model_request" || fault.Details.Data.(protocol.FaultDetailsModelRequestPayload).Reason != test.reason {
				t.Fatalf("fault = %+v", fault)
			}
		})
	}
}

func TestClassifyContextOverflowWithoutPrimaryErrorCode(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		kind FailureKind
	}{
		{"message", `{"error":{"message":"Your input exceeds the context window of this model. Please adjust your input and try again."}}`, ContextOverflow},
		{"detail", `{"detail":"This model's maximum context length is 8192 tokens."}`, ContextOverflow},
		{"string error", `{"error":"context window exhausted"}`, ContextOverflow},
		{"JSON string", `"Context window exhausted\u002e"`, ContextOverflow},
		{"plain text", `This model's maximum context length is 8192 tokens.`, ContextOverflow},
		{"nested type", `{"response":{"error":{"code":"invalid_request","type":"context_window_exceeded"}}}`, ContextOverflow},
		{"echoed request", `{"error":{"message":"Invalid options"},"request":{"input":"What is the maximum context length?"}}`, InvalidRequest},
		{"echoed array", `[{"input":"maximum context length exceeded"}]`, InvalidRequest},
		{"generic bad request", `{"error":{"message":"The request could not be processed. Please check the request parameters."}}`, InvalidRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure := Classify(&fantasy.ProviderError{StatusCode: 400, ResponseBody: []byte(test.body)})
			if failure.Kind != test.kind || failure.Retryable() {
				t.Fatalf("classification: kind=%s retryable=%t", failure.Kind, failure.Retryable())
			}
		})
	}
}

func TestClassifyHTTPRetryUsesOnlyTheDiagnostic(t *testing.T) {
	for _, test := range []struct {
		name, body string
		kind       FailureKind
	}{
		{"echoed concurrency", `{"error":{"message":"Invalid options"},"request":{"input":"Too many concurrent requests"}}`, InvalidRequest},
		{"echoed quota", `{"error":{"message":"Invalid options"},"request":{"input":"All available accounts exhausted"}}`, InvalidRequest},
		{"echoed array", `[{"input":"Too many concurrent requests"}]`, InvalidRequest},
		{"plain concurrency", `Too many concurrent requests`, RateLimited},
		{"plain quota", `All available accounts exhausted`, Quota},
		{"JSON string", `"Too many \u0063oncurrent requests"`, RateLimited},
		{"nested string error", `{"response":{"error":"All available accounts exhausted"}}`, Quota},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure := Classify(&fantasy.ProviderError{StatusCode: http.StatusBadRequest, ResponseBody: []byte(test.body)})
			throttled := test.kind == RateLimited
			if failure.Kind != test.kind || failure.Retryable() != throttled || failure.ConcurrencyLimited() != throttled {
				t.Fatalf("kind=%s retryable=%t concurrency limited=%t", failure.Kind, failure.Retryable(), failure.ConcurrencyLimited())
			}
		})
	}
}

func TestHTTP503UpstreamRateLimitClassification(t *testing.T) {
	for _, test := range []struct {
		name, body, message string
		status              int
		kind                FailureKind
	}{
		{"structured", `{"error":{"message":"Gateway: Upstream rate limit exceeded, please retry later"}}`, "", 503, RateLimited},
		{"JSON string", `"Upstream rate limit exceeded"`, "", 503, RateLimited},
		{"plain text", `UPSTREAM RATE LIMIT EXCEEDED`, "", 503, RateLimited},
		{"provider message", "", "Upstream rate limit exceeded", 503, RateLimited},
		{"other status", `{"error":{"message":"Upstream rate limit exceeded"}}`, "", 502, Unavailable},
		{"generic 503", `{"error":{"message":"Service unavailable"}}`, "", 503, Unavailable},
		{"echoed request", `{"error":{"message":"Service unavailable"},"request":{"input":"Upstream rate limit exceeded"}}`, "", 503, Unavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure := Classify(&fantasy.ProviderError{
				StatusCode: test.status, ResponseBody: []byte(test.body), Message: test.message,
				ResponseHeaders: map[string]string{"Retry-After": "45"},
			})
			if failure.Kind != test.kind || !failure.Retryable() || failure.ConcurrencyLimited() {
				t.Fatalf("kind=%s retryable=%t concurrency limited=%t", failure.Kind, failure.Retryable(), failure.ConcurrencyLimited())
			}
			if got := retryHint(failure, time.Time{}); got != 45*time.Second {
				t.Fatalf("retry hint = %s, want 45s", got)
			}
		})
	}
}

func TestBadRequestDiagnostic(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, body string
		kind       FailureKind
		message    string
	}{
		{"redacted detail", `{"message":"Bad Request","detail":"Unsupported private-token parameter"}`, InvalidRequest, "Unsupported [redacted] parameter"},
		{"nested detail", `{"error":{"message":"Bad Request","detail":"Too many concurrent requests"}}`, RateLimited, "Too many concurrent requests"},
		{"context detail", `{"response":{"error":{"message":"Bad Request","detail":"maximum context length exceeded"}}}`, ContextOverflow, "maximum context length exceeded"},
		{"specific message wins", `{"error":{"message":"Invalid option"},"detail":"Too many concurrent requests"}`, InvalidRequest, "Invalid option"},
		{"echoed input ignored", `{"error":{"message":"Bad Request"},"request":{"input":"Too many concurrent requests"}}`, InvalidRequest, "Bad Request"},
		{"image rejection wins", `{"error":{"message":"Bad Request","code":"invalid_image_data","type":"upstream_stream_timeout"}}`, InvalidRequest, "Bad Request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := Classify(&fantasy.ProviderError{StatusCode: http.StatusBadRequest, ResponseBody: []byte(tt.body)}, protocol.NewSecret("private-token"))
			if f.Kind != tt.kind || f.Message != tt.message+" (HTTP 400)" {
				t.Fatalf("kind=%s message=%q", f.Kind, f.Message)
			}
		})
	}
}

func TestFailureRetryHintsCopyAndPrivacy(t *testing.T) {
	const privateAdvice = "private-retry-advice"
	delay := uint64(9000)
	original := &Failure{Kind: Unavailable, Message: "private-token failed", retryAfter: []string{privateAdvice}, retryAfterMs: &delay, overloaded: true, Exhausted: true, WaitExhausted: true}
	copy := Classify(fmt.Errorf("wrapped: %w", original), protocol.NewSecret("private-token"))
	original.retryAfter[0], delay = "changed", 1
	if copy.retryAfter[0] != privateAdvice || copy.retryAfterMs == nil || *copy.retryAfterMs != 9000 || !copy.overloaded || !copy.Exhausted || !copy.WaitExhausted {
		t.Fatal("reclassification aliased or lost retry metadata")
	}
	if copy.Message != "[redacted] failed" {
		t.Fatal("reclassification lost diagnostic redaction")
	}
	for _, value := range []any{copy, Fault(copy)} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), privateAdvice) || strings.Contains(string(encoded), "private-token") {
			t.Fatal("private retry metadata or credentials escaped into serialized diagnostics")
		}
	}
	if strings.Contains(copy.Error(), privateAdvice) {
		t.Fatal("raw retry advice escaped into the failure message")
	}
}

func TestResponseHintsPreserveFailureKind(t *testing.T) {
	for _, kind := range []FailureKind{Authentication, ContextOverflow, Quota, InvalidRequest, InvalidResponse, Cancelled, Other} {
		t.Run(string(kind), func(t *testing.T) {
			failure := Classify(withResponseHints(&Failure{Kind: kind, Message: "failed", overloaded: true}, 503, http.Header{"retry-after": {"7", "11"}}))
			if failure.Kind != kind || failure.Retryable() || failure.overloaded || !slices.Equal(failure.retryAfter, []string{"7", "11"}) || failure.status == nil || *failure.status != 503 {
				t.Fatal("response advice changed a permanent failure or lost its HTTP facts")
			}
		})
	}
}

func TestFaultRecoveryExhaustionReason(t *testing.T) {
	for _, test := range []struct {
		name           string
		attempts, wait bool
		reason         protocol.ConversationRecoveryStop
	}{
		{"attempt limit", true, false, protocol.ConversationRecoveryStopAttemptsExhausted},
		{"wait budget", false, true, protocol.ConversationRecoveryStopWaitExhausted},
		{"wait takes precedence", true, true, protocol.ConversationRecoveryStopWaitExhausted},
	} {
		t.Run(test.name, func(t *testing.T) {
			fault := Fault(&Failure{Kind: Unavailable, Message: "busy", Exhausted: test.attempts, WaitExhausted: test.wait})
			if fault.Details == nil || fault.Details.Kind != "model_recovery" {
				t.Fatal("exhausted recovery became an ordinary request failure")
			}
			details, ok := fault.Details.Data.(protocol.FaultDetailsModelRecoveryPayload)
			if !ok || details.Reason != test.reason || fault.Message != "busy" {
				t.Fatal("recovery exhaustion lost its reason or underlying diagnostic")
			}
		})
	}
}

func TestResponsesStreamFailureKeepsProviderMessage(t *testing.T) {
	const diagnostic = "The service is temporarily unavailable. Please retry later."
	for _, message := range []string{diagnostic, diagnostic + " (request id: fixture-request)"} {
		event := fmt.Sprintf(`data: {"type":"response.failed","response":{"error":{"code":"server_error","message":%q}}}`, message)
		server := serverFixture(t, event+"\n\n")
		language, err := newSDK(t.Context(), transportConfig{Kind: "responses", Model: "fixture", Endpoint: server.URL, Key: "fixture-key"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = language.Generate(t.Context(), requestCall(t, "responses"))
		failure := Classify(err)
		if failure == nil || failure.Kind != Unavailable || !failure.Retryable() || failure.status == nil || *failure.status != http.StatusOK {
			t.Fatalf("lost stream failure or HTTP status: %+v", failure)
		}
		if failure.Message != message {
			t.Errorf("message = %q, want %q", failure.Message, message)
		}
	}
}

const sseForbiddenError = `{"type":"error","error":{"type":"upstream_error","message":"Upstream access forbidden, please contact administrator"}}`

func anthropicErrorSSE(payload string) string {
	return "event: ping\ndata: {\"type\":\"ping\"}\n\n" + "event: error\ndata: " + payload + "\n\n"
}

func TestClassifySSEError(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, payload        string
		kind                 FailureKind
		forbidden, retryable bool
	}{
		{"captured forbidden", sseForbiddenError, Authentication, true, true},
		{"upstream code only", `{"type":"error","error":{"type":"upstream_error"}}`, Authentication, true, true},
		{"top level permission", `{"type":"permission_denied","message":"The account was refused"}`, Authentication, true, true},
		{"forbidden message", `{"type":"error","error":{"message":"Upstream account is blocked."}}`, Authentication, true, true},
		{"unauthorized message overrides generic code", `{"type":"error","error":{"type":"upstream_error","message":"Invalid API key."}}`, Authentication, false, false},
		{"authentication code", `{"type":"error","error":{"type":"authentication_error","message":"Credential rejected."}}`, Authentication, false, false},
		{"balance code overrides permission", `{"type":"error","error":{"code":"insufficient_balance","type":"permission_denied","message":"Forbidden"}}`, Quota, false, false},
		{"quota message", `{"type":"error","error":{"type":"upstream_error","message":"Quota exceeded."}}`, Quota, false, false},
		{"pool exhausted keeps quota", `{"type":"error","error":{"type":"upstream_error","message":"All available accounts exhausted"}}`, Quota, false, false},
		{"rate limit message", `{"type":"error","error":{"type":"upstream_error","message":"Upstream: too many requests."}}`, RateLimited, false, true},
		{"bad request", `{"type":"error","error":{"code":400,"type":"invalid_request_error","message":"Forbidden field in request."}}`, InvalidRequest, false, false},
		{"unknown with echoed request", `{"type":"error","error":{"type":"other_error","message":"Unexpected event."},"request":{"input":"Forbidden, invalid API key"}}`, InvalidResponse, false, false},
		{"content block is not an account block", `{"type":"error","error":{"type":"other_error","message":"Blocked by moderation."}}`, InvalidResponse, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := serverFixture(t, anthropicErrorSSE(test.payload))
			language, err := newSDK(t.Context(), transportConfig{Kind: "anthropic", Model: "fixture", Endpoint: server.URL, Key: "fixture-key"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = language.Generate(t.Context(), requestCall(t, "anthropic"))
			failure := Classify(err)
			if failure == nil || failure.status == nil || *failure.status != http.StatusOK {
				t.Fatalf("expected a stream error with HTTP 200, got %+v", failure)
			}
			if failure.Kind != test.kind || failure.forbidden != test.forbidden || failure.Retryable() != test.retryable {
				t.Fatalf("kind=%s forbidden=%t retryable=%t; want %s/%t/%t", failure.Kind, failure.forbidden, failure.Retryable(), test.kind, test.forbidden, test.retryable)
			}
		})
	}
}

func TestSSEForbiddenUsesSharedRetry(t *testing.T) {
	t.Parallel()
	refused := anthropicErrorSSE(sseForbiddenError)
	server := serverFixture(t, refused, refused, string(fixture(t, "anthropic-text.sse")))
	language, err := newSDK(t.Context(), transportConfig{Kind: "anthropic", Model: "fixture", Endpoint: server.URL, Key: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	var attempts []Attempt
	err = Run(t.Context(), language, requestCall(t, "anthropic"), Main, &policyClock{}, func(attempt Attempt) error {
		attempts = append(attempts, attempt)
		return nil
	}, func(fantasy.StreamPart) bool { return true }, nil)
	requests := server.captured()
	if err != nil || len(requests) != 3 || len(attempts) != 3 || attempts[2].Failure != nil {
		t.Fatalf("expected recovery after two refusals: requests=%d attempts=%d err=%v", len(requests), len(attempts), err)
	}
	for _, attempt := range attempts[:2] {
		if attempt.Failure == nil || !attempt.Failure.forbidden || attempt.RetryDelay == nil ||
			attempt.Verdict == nil || attempt.Verdict.Code != "authentication" ||
			!slices.Contains(attempt.Verdict.Actions, "diagnosis_action_route") ||
			!slices.Contains(attempt.Verdict.Actions, "diagnosis_action_account") ||
			attempt.Status == nil || *attempt.Status != http.StatusOK ||
			attempt.EndKind == nil || *attempt.EndKind != protocol.ConversationObservationEndKindStreamError {
			t.Fatalf("retry lost its classification or wire facts: %+v", attempt)
		}
	}
	for _, request := range requests[1:] {
		if string(request.Raw) != string(requests[0].Raw) {
			t.Fatal("retry changed the captured request body")
		}
	}
}

func TestErrorResponseFormatAndUpstreamClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		err        error
		wantFormat ResponseFormat
		wantClass  UpstreamErrorClass
	}{
		{
			name:       "html gateway page",
			err:        &fantasy.ProviderError{StatusCode: 502, ResponseBody: []byte("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>")},
			wantFormat: ResponseFormatHTML,
			wantClass:  UpstreamErrorHTMLGateway,
		},
		{
			name:       "plain text appeal on 200",
			err:        &fantasy.ProviderError{StatusCode: 200, ResponseBody: []byte("Submit Appeal: https://example.invalid/appeal")},
			wantFormat: ResponseFormatPlainText,
			wantClass:  "",
		},
		{
			name:       "empty body on 503",
			err:        &fantasy.ProviderError{StatusCode: 503},
			wantFormat: ResponseFormatEmpty,
			wantClass:  "",
		},
		{
			name:       "json invalid key",
			err:        &fantasy.ProviderError{StatusCode: 401, ResponseBody: []byte(`{"error":{"code":"invalid_api_key","message":"bad key"}}`)},
			wantFormat: ResponseFormatJSON,
			wantClass:  UpstreamErrorInvalidKey,
		},
		{
			name:       "json forbidden rotation",
			err:        &fantasy.ProviderError{StatusCode: 403, ResponseBody: []byte(`{"error":{"message":"account restricted"}}`)},
			wantFormat: ResponseFormatJSON,
			wantClass:  UpstreamErrorForbidden,
		},
		{
			name:       "json concurrency limit",
			err:        &fantasy.ProviderError{StatusCode: 429, ResponseBody: []byte(`{"error":{"message":"Concurrency limit exceeded"}}`)},
			wantFormat: ResponseFormatJSON,
			wantClass:  UpstreamErrorConcurrencyLimit,
		},
		{
			name:       "json overloaded",
			err:        &fantasy.ProviderError{StatusCode: 529, ResponseBody: []byte(`{"error":{"type":"overloaded_error","message":"busy"}}`)},
			wantFormat: ResponseFormatJSON,
			wantClass:  UpstreamErrorOverloaded,
		},
		{
			name:       "json context overflow",
			err:        &fantasy.ProviderError{StatusCode: 400, ResponseBody: []byte(`{"error":{"code":"context_length_exceeded","message":"too long"}}`)},
			wantFormat: ResponseFormatJSON,
			wantClass:  UpstreamErrorContextOverflow,
		},
		{
			name:       "json usage missing",
			err:        &fantasy.ProviderError{StatusCode: 200, ResponseBody: []byte(`{"error":{"code":"upstream_usage_missing","message":"usage absent"}}`)},
			wantFormat: ResponseFormatJSON,
			wantClass:  UpstreamErrorUsageMissing,
		},
		{
			name:       "json stream interrupted",
			err:        &fantasy.ProviderError{StatusCode: 200, ResponseBody: []byte(`{"error":{"code":"upstream_stream_interrupted","message":"Upstream response stream was interrupted"}}`)},
			wantFormat: ResponseFormatJSON,
			wantClass:  UpstreamErrorStreamInterrupted,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Classify(tc.err)
			if f.ResponseFormat() != tc.wantFormat || f.UpstreamClass() != tc.wantClass {
				t.Fatalf("Classify() format=%q class=%q, want format=%q class=%q", f.ResponseFormat(), f.UpstreamClass(), tc.wantFormat, tc.wantClass)
			}
		})
	}
}
