package telemetry

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/logging"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
)

func modelRequestFields(outcome, reason string, attempts, status uint64) logging.Fields {
	fields := logging.Fields{
		"area": "agent", "operation": "model_request", "phase": logging.Failed, "code": "unavailable",
		"retry_outcome": outcome, "reason_code": reason, "attempts": attempts,
	}
	if outcome == "recovered" {
		fields["phase"] = logging.Completed
	}
	if status != 0 {
		fields["http_status"] = status
	}
	return fields
}

func checkModelRequestFields(t *testing.T, got, want logging.Fields) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("model request fields = %v, want only %v", got, want)
	}
	for key, value := range want {
		if n, ok := value.(uint64); ok {
			value = float64(n) // JSON numbers in an untyped Sentry context.
		}
		if got[key] != value {
			t.Errorf("model request %s = %v, want %v", key, got[key], value)
		}
	}
}

func checkModelRequestReport(t *testing.T, body []byte, level sentry.Level, fields logging.Fields) sentry.Event {
	t.Helper()
	assertClean(t, "model request report", body)
	event := sentry.Event{}
	lines := bytes.SplitN(body, []byte("\n"), 4)
	if len(lines) < 3 || json.Unmarshal(lines[2], &event) != nil {
		t.Fatal("invalid Sentry envelope")
	}
	message := "agent.model_request:unavailable:" + fields["reason_code"].(string)
	if class, ok := fields["upstream_error_class"].(string); ok {
		message += ":" + class
	}
	if level == sentry.LevelWarning {
		message += ":recovered"
	}
	if event.Message != message || event.Level != level || event.Tags["sailry.retry_outcome"] != fields["retry_outcome"] {
		t.Errorf("model report = %q/%s %v, want %q/%s", event.Message, event.Level, event.Tags, message, level)
	}
	if event.Tags["sailry.reason_code"] != fields["reason_code"] {
		t.Errorf("model request reason tag = %q, want %q", event.Tags["sailry.reason_code"], fields["reason_code"])
	}
	checkModelRequestFields(t, logging.Fields(event.Contexts["sailry"]), fields)
	if event.EventID == "" || len(event.Fingerprint) != 1 || event.Fingerprint[0] == "" || len(event.Exception) != 1 {
		t.Fatalf("missing reporting identity or exception: id=%q fingerprint=%v exceptions=%d", event.EventID, event.Fingerprint, len(event.Exception))
	}
	if m := event.Exception[0].Mechanism; m == nil || m.Handled == nil || !*m.Handled {
		t.Error("model request exception is not marked handled")
	}
	return event
}

func TestModelRequestReportConsent(t *testing.T) {
	for _, test := range []struct {
		name                   string
		errors, metrics        bool
		envKey, envValue       string
		wantUsage, wantReports int
	}{
		{name: "error consent only", errors: true, wantReports: 1},
		{name: "usage consent only", metrics: true, wantUsage: 2},
		{name: "both on", errors: true, metrics: true, wantUsage: 2, wantReports: 1},
		{name: "both off"},
		{name: "do not track", errors: true, metrics: true, envKey: "DO_NOT_TRACK", envValue: "1"},
		{name: "telemetry off", errors: true, metrics: true, envKey: "SAILRY_TELEMETRY", envValue: "off"},
		{name: "no Sentry endpoint", errors: true, metrics: true, envKey: "SAILRY_SENTRY_DSN", envValue: " ", wantUsage: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := map[string]string{"SAILRY_SENTRY_DSN": "http://public@reports.invalid/42", "SAILRY_TELEMETRY_KEY": "test-key"}
			if test.envKey != "" {
				env[test.envKey] = test.envValue
			}
			remote := &endpoints{}
			c := New(Options{Transport: remote, Timer: remote.timer, Lookup: func(key string) string { return env[key] }})
			t.Cleanup(c.Close)
			c.Configure(protocol.TelemetrySettings{InstallationID: uuid.New(), Errors: test.errors, Metrics: test.metrics})
			c.Observe(ModelRequest(Model{API: protocol.ConversationModelApiResponses, Authentication: protocol.AuthenticationApiKey, Model: "custom"}, "error", nil, nil, nil, Tokens{}))
			c.Record(slog.LevelWarn, modelRequestFields("recovered", "model_network", 2, 0))
			c.Record(slog.LevelError, modelRequestFields("failed", "model_network", 3, 0))
			c.reports.Wait()
			c.Close()
			usage, reports := remote.sent()
			if len(usage) != test.wantUsage || len(reports) != test.wantReports {
				t.Errorf("sent %d usage batches and %d reports, want %d and %d", len(usage), len(reports), test.wantUsage, test.wantReports)
			}
		})
	}
}

func TestModelRequestReportMalformedFields(t *testing.T) {
	c, endpoint := control(true, false)
	defer c.Close()
	for _, overrides := range []logging.Fields{
		{"retry_outcome": nil, "reason_code": nil, "attempts": nil},
		{"reason_code": "planted_private_reason"},
		{"attempts": uint64(1)},
		{"attempts": uint64(1_000_001)},
		{"phase": logging.Failed},
		{"operation": "unrelated_operation"},
	} {
		fields := modelRequestFields("recovered", "model_network", 2, http.StatusBadGateway)
		maps.Copy(fields, overrides)
		c.Record(slog.LevelWarn, fields)
	}
	want := modelRequestFields("failed", "model_network", 3, 0)
	fields := maps.Clone(want)
	fields["http_status"] = uint64(600)
	c.Record(slog.LevelError, fields)
	c.reports.Wait()
	_, reports := endpoint.sent()
	if len(reports) != 1 {
		t.Fatalf("unclassified recovery warnings must not report; got %d reports, want only the failure", len(reports))
	}
	event := checkModelRequestReport(t, reports[0], sentry.LevelError, want)
	for _, breadcrumb := range event.Breadcrumbs {
		for _, key := range []string{"retry_outcome", "reason_code", "attempts", "http_status"} {
			if _, exists := breadcrumb.Data[key]; exists {
				t.Errorf("unclassified recovery breadcrumb carried %q", key)
			}
		}
	}
}

func TestModelRequestStructuredEnumsAndCompactionBreadcrumb(t *testing.T) {
	c, endpoint := control(true, false)
	defer c.Close()

	// Compaction summary warning becomes a safe structural breadcrumb with no raw text.
	c.Record(slog.LevelWarn, logging.Fields{
		"area": "agent", "operation": "compaction_summary", "phase": logging.Failed,
		"session": "private-session", "turn": "private-turn", "provider": plantedName, "model": "private-model",
		"response":     "Submit Appeal: https://private.invalid/appeal",
		"output_bytes": uint64(42), "output_bytes_bucket": "tiny", "response_format": "plain_text",
		"has_fence": false, "has_brace": false, "has_heading": false,
	})

	// Valid enums pass through and appear as tags + context.
	valid := modelRequestFields("failed", "model_unavailable", 3, http.StatusBadGateway)
	valid["response_format"] = "html"
	valid["upstream_error_class"] = "html_gateway"
	c.Record(slog.LevelError, valid)
	c.reports.Wait()

	// Arbitrary/planted strings in those keys are strictly dropped.
	planted := modelRequestFields("failed", "model_authentication", 1, http.StatusUnauthorized)
	planted["response_format"] = plantedSecret
	planted["upstream_error_class"] = "raw upstream message " + plantedPath
	c.Record(slog.LevelError, planted)
	c.reports.Wait()
	_, reports := endpoint.sent()
	if len(reports) != 2 {
		t.Fatalf("got %d reports, want 2", len(reports))
	}

	first := checkModelRequestReport(t, reports[0], sentry.LevelError, valid)
	if first.Tags["sailry.response_format"] != "html" || first.Tags["sailry.upstream_error_class"] != "html_gateway" {
		t.Fatalf("missing structured tags on first report: %v", first.Tags)
	}
	if len(first.Breadcrumbs) != 1 {
		t.Fatalf("expected 1 compaction_summary breadcrumb, got %d", len(first.Breadcrumbs))
	}
	crumb := first.Breadcrumbs[0].Data
	if crumb["response_format"] != "plain_text" || crumb["output_bytes_bucket"] != "tiny" ||
		crumb["has_fence"] != false || crumb["has_brace"] != false || crumb["has_heading"] != false {
		t.Fatalf("compaction_summary breadcrumb lost safe structural fields: %v", crumb)
	}
	for _, forbidden := range []string{"session", "turn", "provider", "model", "response", "output_bytes"} {
		if _, exists := crumb[forbidden]; exists {
			t.Fatalf("compaction_summary breadcrumb leaked %q", forbidden)
		}
	}

	wantSecond := modelRequestFields("failed", "model_authentication", 1, http.StatusUnauthorized)
	second := checkModelRequestReport(t, reports[1], sentry.LevelError, wantSecond)
	if _, ok := second.Tags["sailry.response_format"]; ok {
		t.Fatalf("planted response_format leaked into tags: %v", second.Tags)
	}
	if _, ok := second.Tags["sailry.upstream_error_class"]; ok {
		t.Fatalf("planted upstream_error_class leaked into tags: %v", second.Tags)
	}
}

func TestRecoveredRequestBurstsAndFinalFailures(t *testing.T) {
	c, remote := control(true, false)
	defer c.Close()
	fields := modelRequestFields("recovered", "model_network", 2, 502)
	for range burstCount - 1 {
		c.Record(slog.LevelWarn, fields)
	}
	c.Record(slog.LevelWarn, modelRequestFields("recovered", "model_rate_limited", 2, 429))
	c.Record(slog.LevelError, modelRequestFields("failed", "model_not_configured", 1, 0))
	c.Record(slog.LevelError, logging.Fields{"code": "cancelled", "phase": logging.Failed})
	c.reports.Wait()
	if _, reports := remote.sent(); len(reports) != 0 {
		t.Fatal("mixed recoveries, cancellation or missing setup emitted an error")
	}
	id := uuid.New()
	c.Configure(protocol.TelemetrySettings{InstallationID: id, Errors: true})
	for range burstCount - 1 {
		c.Record(slog.LevelWarn, fields)
	}
	c.reports.Wait()
	if _, reports := remote.sent(); len(reports) != 0 {
		t.Fatal("burst state survived identity reset")
	}
	for range burstCount + 1 {
		c.Record(slog.LevelWarn, fields)
	}
	c.reports.Wait()
	c.Record(slog.LevelError, modelRequestFields("failed", "model_network", 3, 502))
	c.reports.Wait()
	_, reports := remote.sent()
	if len(reports) != 2 {
		t.Fatalf("expected one burst and one failure, got %d", len(reports))
	}
	fields["count"] = uint64(burstCount)
	warning := checkModelRequestReport(t, reports[0], sentry.LevelWarning, fields)
	if len(warning.Breadcrumbs) != 1 {
		t.Fatal("identical warnings displaced other breadcrumbs")
	}
	failure := checkModelRequestReport(t, reports[1], sentry.LevelError, modelRequestFields("failed", "model_network", 3, 502))
	if warning.Fingerprint[0] == failure.Fingerprint[0] {
		t.Fatal("burst and failure merged")
	}
}

func TestModelRequestLoggingEmitEndToEnd(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(root, "profile")
	closeLog, err := logging.Install(profile, "host")
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()

	c, endpoint := control(true, false)
	defer c.Close()
	logging.SetReportWithTrace(c.RecordWithTrace)
	defer logging.SetReportWithTrace(nil)

	// Production compaction_summary shape via logging.Emit -> handler/collect -> Remote -> RecordWithTrace.
	logging.Emit(slog.LevelWarn,
		slog.String("area", "agent"),
		slog.String("operation", "compaction_summary"),
		slog.String("phase", logging.Failed),
		slog.String("session", "private-session"),
		slog.String("turn", "private-turn"),
		slog.String("provider", plantedName),
		slog.String("model", "private-model"),
		slog.Int("output_bytes", 42),
		slog.String("output_bytes_bucket", "tiny"),
		slog.String("response_format", "plain_text"),
		slog.Int("output_lines", 2),
		slog.Bool("has_fence", true),
		slog.Bool("has_brace", false),
		slog.Bool("has_heading", true),
	)

	// Production model_request shape via logging.Emit with structured enums.
	logging.Emit(slog.LevelError,
		slog.String("area", "agent"),
		slog.String("operation", "model_request"),
		slog.String("phase", logging.Failed),
		slog.String("retry_outcome", "failed"),
		slog.String("code", "unavailable"),
		slog.String("reason_code", "model_unavailable"),
		slog.Uint64("attempts", 3),
		slog.Uint64("http_status", http.StatusBadGateway),
		slog.String("response_format", "html"),
		slog.String("upstream_error_class", "html_gateway"),
	)
	c.reports.Wait()

	// Planted arbitrary strings in response_format / upstream_error_class are dropped by Remote.
	logging.Emit(slog.LevelError,
		slog.String("area", "agent"),
		slog.String("operation", "model_request"),
		slog.String("phase", logging.Failed),
		slog.String("retry_outcome", "failed"),
		slog.String("code", "unavailable"),
		slog.String("reason_code", "model_authentication"),
		slog.Uint64("attempts", 1),
		slog.Uint64("http_status", http.StatusUnauthorized),
		slog.String("response_format", plantedSecret),
		slog.String("upstream_error_class", "raw upstream "+plantedPath),
	)
	c.reports.Wait()

	// Queue race burst via logging.Emit reaches queueBurstLocked on the 10th warning.
	for range burstCount {
		logging.Emit(slog.LevelWarn,
			slog.String("area", "command"),
			slog.String("operation", "guide_queued_turn"),
			slog.String("phase", logging.Failed),
			slog.String("code", "conflict"),
			slog.String("reason_code", "recipient_stopping"),
			slog.String("detail", plantedPath),
			slog.String("request", plantedSecret),
		)
	}
	c.reports.Wait()

	_, reports := endpoint.sent()
	if len(reports) != 3 {
		t.Fatalf("got %d reports, want 3", len(reports))
	}

	wantFirst := modelRequestFields("failed", "model_unavailable", 3, http.StatusBadGateway)
	wantFirst["response_format"] = "html"
	wantFirst["upstream_error_class"] = "html_gateway"
	first := checkModelRequestReport(t, reports[0], sentry.LevelError, wantFirst)
	if first.Tags["sailry.response_format"] != "html" || first.Tags["sailry.upstream_error_class"] != "html_gateway" {
		t.Fatalf("missing structured tags on first report: %v", first.Tags)
	}
	if len(first.Breadcrumbs) != 1 {
		t.Fatalf("expected 1 compaction_summary breadcrumb, got %d", len(first.Breadcrumbs))
	}
	crumb := first.Breadcrumbs[0].Data
	if crumb["response_format"] != "plain_text" || crumb["output_bytes_bucket"] != "tiny" ||
		crumb["has_fence"] != true || crumb["has_brace"] != false || crumb["has_heading"] != true {
		t.Fatalf("compaction_summary breadcrumb lost safe structural fields through logging.Emit: %v", crumb)
	}
	for _, forbidden := range []string{"session", "turn", "provider", "model", "output_bytes", "output_lines"} {
		if _, exists := crumb[forbidden]; exists {
			t.Fatalf("compaction_summary breadcrumb leaked %q", forbidden)
		}
	}

	wantSecond := modelRequestFields("failed", "model_authentication", 1, http.StatusUnauthorized)
	second := checkModelRequestReport(t, reports[1], sentry.LevelError, wantSecond)
	if _, ok := second.Tags["sailry.response_format"]; ok {
		t.Fatalf("planted response_format leaked into tags: %v", second.Tags)
	}
	if _, ok := second.Tags["sailry.upstream_error_class"]; ok {
		t.Fatalf("planted upstream_error_class leaked into tags: %v", second.Tags)
	}

	assertClean(t, "queue race burst report", reports[2])
	var queueEvent sentry.Event
	queueLines := bytes.SplitN(reports[2], []byte("\n"), 4)
	if len(queueLines) < 3 || json.Unmarshal(queueLines[2], &queueEvent) != nil {
		t.Fatal("invalid Sentry envelope for queue burst")
	}
	if queueEvent.Tags["sailry.reason_code"] != "recipient_stopping" || queueEvent.Contexts["sailry"]["count"] != float64(burstCount) {
		t.Fatalf("queue burst event = %+v", queueEvent)
	}
}
