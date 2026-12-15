package node

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/logging"
	"github.com/ai-poet/cheaprouter-harness/internal/node/plugins"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/node/telemetry"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestStartSessionFailureTraceAndReplay(t *testing.T) {
	t.Setenv("SAILRY_TELEMETRY", "off")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(root, "profile")
	closeLog, err := logging.Install(profile, "host")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeLog)
	node, err := startFixtureNode(t.Context(), profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })
	session := sessionFixture(t, node)
	// A real storage constraint fails after admission, inside session creation.
	if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
		_, err := db.ExecContext(t.Context(), "CREATE UNIQUE INDEX private_fixture_index ON sessions(owner)")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	draft := protocol.DefaultConversationStart()
	draft.Config, draft.Execution, draft.UseExplicitConfig = &session.Config, protocol.ConversationExecutionModel, true
	draft.Message.Text = "private_fixture_message"
	request := protocol.NewRequest(node.ID(), protocol.Command{Kind: "start_session", Data: &draft})
	second := protocol.NewRequest(node.ID(), request.Command)
	var levels []slog.Level
	var reports []logging.Fields
	var stack []uintptr
	logging.SetReportWithTrace(func(level slog.Level, fields logging.Fields, pcs []uintptr) {
		if fields["request"] != request.ID.String() && fields["request"] != second.ID.String() {
			return
		}
		levels = append(levels, level)
		reports = append(reports, logging.Remote(fields))
		if level == slog.LevelError {
			stack = pcs
		}
	})
	defer logging.SetReport(nil)
	logPath, err := logging.CurrentFile()
	if err != nil {
		t.Fatal(err)
	}
	var originalRef string
	for i := range 2 {
		a, err := node.Dispatch(t.Context(), node.ID(), request)
		if err != nil {
			t.Fatal(err)
		}
		result := <-a.Completion
		if result.Fault == nil || result.Fault.Code != protocol.ErrorCodeInternal || !result.Fault.ReportOwned ||
			result.Fault.ReportIncident != (i == 0) || strings.Contains(result.Fault.Message, "private_fixture") {
			t.Fatalf("fault %d = %+v", i, result.Fault)
		}
		if i == 0 {
			originalRef = result.Fault.ReportRef
		} else if _, err := logging.IncidentTail(logPath, result.Fault.ReportRef, time.Time{}); !errors.Is(err, logging.ErrUnavailable) {
			t.Fatalf("receipt replay created a selectable incident: %v", err)
		}
	}
	if _, err := logging.IncidentTail(logPath, originalRef, time.Time{}); err != nil {
		t.Fatalf("original incident is unavailable after replay: %v", err)
	}
	if len(reports) != 2 || levels[0] != slog.LevelError || levels[1] != slog.LevelWarn ||
		reports[0]["stage"] != "session_create" || reports[0]["cause_code"] != "storage_constraint" ||
		reports[0]["command_stage"] != "completion" || reports[1]["stage"] != "receipt_lookup" ||
		strings.Contains(fmt.Sprint(reports), "private_fixture") {
		t.Fatalf("levels %v, reports %v", levels, reports)
	}
	checkOrigin := func(suffix string) {
		t.Helper()
		frames := runtime.CallersFrames(stack)
		for {
			frame, more := frames.Next()
			if strings.HasSuffix(frame.Function, suffix) {
				return
			}
			if !more {
				t.Fatalf("missing origin frame %q", suffix)
			}
		}
	}
	checkOrigin(".createOrdinaryStartSession")

	// Reject a new request before session creation, in the ledger insert.
	if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
		if _, err := db.ExecContext(t.Context(), "CREATE UNIQUE INDEX private_fixture_admit ON requests(status) WHERE status='admitted'"); err != nil {
			return err
		}
		_, err := db.ExecContext(t.Context(), "INSERT INTO requests(caller,id,body,status) VALUES(x'00','fixture',x'00','admitted')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err = node.Dispatch(t.Context(), node.ID(), second)
	fault, ok := errors.AsType[*protocol.Fault](err)
	if !ok || fault.Code != protocol.ErrorCodeInternal || !fault.ReportOwned || !fault.ReportIncident ||
		len(reports) != 3 || levels[2] != slog.LevelError || reports[2]["stage"] != "receipt_admit" ||
		reports[2]["cause_code"] != "storage_constraint" || reports[2]["command_stage"] != "admission" ||
		strings.Contains(fmt.Sprint(reports[2]), "private_fixture") {
		t.Fatalf("admission fault %v, reports %v", err, reports)
	}
	checkOrigin("admission.Admit")
}

func TestCommandTraceKeepsUncertainOutcomesAndDropsRetryMarkers(t *testing.T) {
	var trace commandTrace
	trace.capture("transaction", store.ErrSessionRemovalActive)
	trace.replay(&protocol.Fault{Code: protocol.ErrorCodeOutcomeUnknown})
	if trace.stage != "" || trace.stack.Key != "" || trace.replayed {
		t.Fatal("an internal retry or unknown outcome looked like a completed failure")
	}
}

func TestModelRequestAndPluginCommandTelemetryEndToEnd(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(root, "profile")
	closeLog, err := logging.Install(profile, "host")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeLog)

	server := newSentryFixture(t)
	usage := &usageFixture{}
	node, err := StartWithOptions(t.Context(), profile, Options{
		MCP: fixtureMCPOptions(),
		Telemetry: telemetry.Options{
			Transport: usage,
			Timer:     usage.timer,
			Lookup:    environment(map[string]string{"SAILRY_SENTRY_DSN": server.dsn()}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })

	// Install a fixture plugin without a settings contribution so a transient
	// read_plugin_settings call normalizes to plugin_command with source_kind.
	var ref protocol.PluginReference
	if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
		info := protocol.DefaultPluginInfo()
		info.Summary.Name = "secret-plugin-fixture"
		info.Summary.Version = new("0.1.0")
		info.Summary.Digest = strings.Repeat("a", 64)
		info.Summary.Enabled = true
		info.Summary.Compatibility = protocol.PluginCompatibility{Kind: "compatible"}
		ext := protocol.DefaultPluginExtension()
		ext.ApiVersion = "v1"
		info.Extension = &ext
		installed, err := store.InstallPlugin(t.Context(), db, info, 0, true)
		if err != nil {
			return err
		}
		ref = plugins.PackageReference(installed)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Production model_request emitter through logging.Emit -> handler -> Remote -> telemetry.
	recordModelRequest(model.RequestObservation{
		Outcome:        model.RequestFailed,
		Attempts:       3,
		Failure:        model.Unavailable,
		Status:         http.StatusBadGateway,
		ResponseFormat: model.ResponseFormatHTML,
		UpstreamClass:  model.UpstreamErrorHTMLGateway,
	})

	// 2. Real Node.Dispatch of a plugin read command -> commandSpan(plugin_command + source_kind) -> stage=plugin_resources.
	pluginReq := protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "read_plugin_settings",
		Data: protocol.CommandReadPluginSettingsPayload{Package: ref},
	})
	pluginReq.Plugin = &protocol.PluginContext{
		Package: ref,
		Surface: protocol.PluginDesktopSurface{Kind: "settings"},
	}
	if resp := dispatchFixture(t, node, node.ID(), pluginReq); resp.Fault == nil || resp.Fault.Code != protocol.ErrorCodePermissionDenied {
		t.Fatalf("expected permission_denied for plugin without settings contribution, got %+v", resp.Fault)
	}

	for deadline := time.Now().Add(testBudget() / 3); server.count() < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Sentry reports = %d, want 2", server.count())
		}
	}

	server.mu.Lock()
	bodies := append([][]byte(nil), server.bodies[:2]...)
	server.mu.Unlock()

	var sawModel, sawPlugin bool
	for _, raw := range bodies {
		if bytes.Contains(raw, []byte("secret-plugin-fixture")) || bytes.Contains(raw, []byte("read_plugin_settings")) || bytes.Contains(raw, []byte("source_kind")) {
			t.Fatalf("Sentry report leaked local plugin identifiers or source_kind: %s", raw)
		}
		lines := bytes.Split(raw, []byte("\n"))
		if len(lines) < 3 {
			t.Fatalf("malformed Sentry envelope: %s", raw)
		}
		var event struct {
			Message  string                    `json:"message"`
			Tags     map[string]string         `json:"tags"`
			Contexts map[string]map[string]any `json:"contexts"`
		}
		if err := json.Unmarshal(lines[2], &event); err != nil {
			t.Fatal(err)
		}
		switch event.Message {
		case "agent.model_request:unavailable:model_unavailable:html_gateway":
			sawModel = true
			if event.Tags["sailry.response_format"] != "html" || event.Tags["sailry.upstream_error_class"] != "html_gateway" ||
				event.Contexts["sailry"]["response_format"] != "html" || event.Contexts["sailry"]["upstream_error_class"] != "html_gateway" {
				t.Fatalf("model_request event missing structured fields: tags=%v ctx=%v", event.Tags, event.Contexts["sailry"])
			}
		case "command.plugin_command:permission_denied:plugin_resources":
			sawPlugin = true
			if event.Tags["sailry.stage"] != "plugin_resources" || event.Contexts["sailry"]["stage"] != "plugin_resources" ||
				event.Contexts["sailry"]["package"] != "third_party" {
				t.Fatalf("plugin_command event missing mapped stage: tags=%v ctx=%v", event.Tags, event.Contexts["sailry"])
			}
		default:
			t.Fatalf("unexpected Sentry event message %q: %s", event.Message, lines[2])
		}
	}
	if !sawModel || !sawPlugin {
		t.Fatalf("missing expected reports: sawModel=%v sawPlugin=%v", sawModel, sawPlugin)
	}
}
