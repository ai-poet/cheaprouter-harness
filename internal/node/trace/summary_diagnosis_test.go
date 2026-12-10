package trace

import (
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"strings"
	"testing"
)

func TestSummaryGroupsDiagnosisLoss(t *testing.T) {
	rows := []row{{Verdict: &protocol.TraceVerdict{Code: "cache_partial", LostTokens: 1024}}, {Verdict: &protocol.TraceVerdict{Code: "cache_partial", LostTokens: 2048}}, {Outcome: "cancelled"}}
	out := string(summary(rows))
	if !strings.Contains(out, "cache_partial: 2; estimated lost tokens: 3072") || !strings.Contains(out, "cancelled: 1") {
		t.Fatal(out)
	}
}

func TestSummaryUpstreamErrorClasses(t *testing.T) {
	type failureInfo = struct {
		Kind           string `json:"kind"`
		UpstreamClass  string `json:"upstream_error_class,omitempty"`
		ResponseFormat string `json:"response_format,omitempty"`
	}
	rows := []row{
		{
			Turn:    protocol.NewTurnID(),
			Attempt: 1,
			Outcome: "failed",
			Status:  502,
			Verdict: &protocol.TraceVerdict{Code: "unavailable", CauseKey: "html_gateway"},
			Failure: &failureInfo{Kind: "unavailable", UpstreamClass: "html_gateway", ResponseFormat: "html"},
		},
		{
			Turn:    protocol.NewTurnID(),
			Attempt: 2,
			Outcome: "failed",
			Status:  429,
			Verdict: &protocol.TraceVerdict{Code: "rate_limited", CauseKey: "concurrency_limit"},
			Failure: &failureInfo{Kind: "rate_limited", UpstreamClass: "sk-planted-secret", ResponseFormat: "arbitrary_pii"},
		},
	}
	out := string(summary(rows))
	for _, want := range []string{
		"## Upstream error classes",
		"- html_gateway: 1",
		"- concurrency_limit: 1",
		"(HTTP 502, class: html_gateway, format: html)",
		"(HTTP 429, class: concurrency_limit)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"sk-planted-secret", "arbitrary_pii"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("summary leaked %q:\n%s", forbidden, out)
		}
	}
}
