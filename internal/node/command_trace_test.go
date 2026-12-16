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

func installTracePlugin(t *testing.T, node *Node, actions ...protocol.PluginAction) protocol.PluginReference {
	t.Helper()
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
		ext.Actions = actions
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

	return ref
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
	ref := installTracePlugin(t, node)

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

func TestQueueConflictTelemetryEndToEnd(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testQueueConflictTelemetry(t, false) })
	t.Run("plugin", func(t *testing.T) { testQueueConflictTelemetry(t, true) })
}

func testQueueConflictTelemetry(t *testing.T, plugin bool) {
	profile := filepath.Join(t.TempDir(), "profile")
	closeLog, err := logging.Install(profile, "host")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeLog)
	server, usage := newSentryFixture(t), &usageFixture{}
	node, err := StartWithOptions(t.Context(), profile, Options{
		MCP: fixtureMCPOptions(),
		Telemetry: telemetry.Options{Transport: usage, Timer: usage.timer,
			Lookup: environment(map[string]string{"SAILRY_SENTRY_DSN": server.dsn()})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })
	session := shutdownSession(t, node, node.ID())
	private := protocol.ConversationInput{Text: "private_queue_message"}
	queue := func() protocol.TurnID {
		return commandFixture(t, node, protocol.Command{Kind: "queue_turn", Data: protocol.CommandQueueTurnPayload{
			Session: session.ID, ExpectedRevision: session.Revision, Message: private,
		}}).Data.(protocol.QueuedTurn).ID
	}
	recipient, turn := queue(), queue()
	commandFixture(t, node, protocol.Command{Kind: "stop_turn", Data: protocol.CommandStopTurnPayload{Turn: recipient}})

	scope := protocol.DefaultPluginContext()
	if plugin {
		scope.Package = installTracePlugin(t, node, protocol.PluginActionControlConversation, protocol.PluginActionReadConversation)
		scope.Session, scope.Worktree = &session.ID, &session.Worktree
	}
	// Correlate the single report for each cause to exactly the tenth new
	// refusal. Neither a replay nor the eleventh warning should produce one.
	want := map[string]string{}
	for _, test := range []struct {
		kind   string
		data   any
		code   protocol.ErrorCode
		reason string
	}{
		{"guide_queued_turn", protocol.CommandGuideQueuedTurnPayload{Turn: turn, Recipient: recipient, ExpectedRevision: 1}, protocol.ErrorCodeConflict, "recipient_not_running"},
		{"move_queued_turn", protocol.CommandMoveQueuedTurnPayload{Session: session.ID, Turn: turn, ExpectedRevision: 1}, protocol.ErrorCodeRevisionConflict, "queue_revision_changed"},
		{"edit_queued_turn", protocol.CommandEditQueuedTurnPayload{Turn: recipient, ExpectedRevision: 1, Message: private}, protocol.ErrorCodeConflict, "queue_item_not_pending"},
		{"start_queued_turn", protocol.CommandStartQueuedTurnPayload{Turn: recipient}, protocol.ErrorCodeConflict, "queue_input_consumed"},
	} {
		if plugin {
			switch test.reason {
			case "queue_revision_changed":
				test.kind = "plugin_transaction"
				test.data = protocol.CommandPluginTransactionPayload{Operations: []protocol.PluginTransactionOperation{{
					Kind: "queue_pause", Data: protocol.PluginTransactionOperationQueuePausePayload{Session: session.ID, ExpectedRevision: 1, Paused: true},
				}}}
			case "queue_item_not_pending":
				test.kind = "read_queued_turn"
				test.data = protocol.CommandReadQueuedTurnPayload{Turn: recipient}
			default:
				continue
			}
		}
		for i := 1; i <= 11; i++ {
			cmd := protocol.Command{Kind: test.kind, Data: test.data}
			if i == 1 && test.kind == "edit_queued_turn" {
				// The read and the edit race the same removal.
				cmd = protocol.Command{Kind: "read_queued_turn", Data: protocol.CommandReadQueuedTurnPayload{Turn: recipient}}
			}
			req := protocol.NewRequest(node.ID(), cmd)
			if plugin {
				req.Plugin = &scope
			}
			fault := dispatchFixture(t, node, node.ID(), req).Fault
			if fault == nil || fault.Code != test.code || !fault.ReportOwned || fault.ReportIncident || !logging.ValidReportRef(fault.ReportRef) {
				t.Fatalf("%s refusal %d: %+v", cmd.Kind, i, fault)
			}
			if i == 2 && cmd.Durable() {
				if replay := dispatchFixture(t, node, node.ID(), req).Fault; replay == nil || replay.Code != test.code || replay.ReportIncident {
					t.Fatalf("%s replay: %+v", cmd.Kind, replay)
				}
			}
			if i == 10 {
				want[test.reason] = fault.ReportRef
			}
		}
	}
	if err := node.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	server.mu.Lock()
	defer server.mu.Unlock()
	if len(server.bodies) != len(want) {
		t.Fatalf("got %d queue reports, want %d", len(server.bodies), len(want))
	}
	for _, body := range server.bodies {
		var event struct {
			Tags     map[string]string
			Contexts map[string]map[string]any
		}
		lines := bytes.SplitN(body, []byte("\n"), 4)
		if len(lines) < 3 || json.Unmarshal(lines[2], &event) != nil || bytes.Contains(body, []byte(private.Text)) || bytes.Contains(body, []byte(turn.String())) {
			t.Fatal("invalid or unredacted queue report")
		}
		fields := event.Contexts["sailry"]
		reason := event.Tags["sailry.reason_code"]
		if ref := want[reason]; ref == "" || fields["report_ref"] != ref || fields["count"] != float64(10) || fields["command_stage"] != "completion" {
			t.Fatalf("unexpected queue burst %q: %v, want tenth report %q", reason, fields, ref)
		}
		if plugin {
			outer, inner := "plugin_command", "read_queued_turn"
			if reason == "queue_revision_changed" {
				outer, inner = "plugin_transaction", "set_queue_paused"
			}
			if fields["operation"] != outer || fields["origin_operation"] != inner || bytes.Contains(body, []byte(scope.Package.Name)) {
				t.Fatalf("unexpected plugin classification: %v", fields)
			}
		}
		delete(want, reason)
	}
}
