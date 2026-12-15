package kit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/logging"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// A failed toast does not make a cancellation, setup state, or conflict an
// error report. An unclassified local failure is still an error.
func TestRecordFailure(t *testing.T) {
	closeLog, err := logging.Install(filepath.Join(t.TempDir(), "profile"), "desktop")
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	var severity slog.Level
	var fields logging.Fields
	logging.SetReport(func(level slog.Level, values logging.Fields) { severity, fields = level, values })
	defer logging.SetReport(nil)
	for _, test := range []struct {
		name    string
		outcome Outcome
		err     error
		level   slog.Level
		code    string
	}{
		{"fault", Failed, &protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: "/private/path"}, slog.LevelError, "unavailable"},
		{"wrapped", Failed, fmt.Errorf("reading: %w", protocol.Fault{Code: protocol.ErrorCodeNotFound}), slog.LevelError, "not_found"},
		{"other error", Failed, errors.New("disk failed"), slog.LevelError, "internal"},
		{"no error", Failed, nil, slog.LevelError, "unspecified"},
		{"setup", Failed, &protocol.Fault{Code: protocol.ErrorCodeNotConfigured, Message: "Git executable not found on execution Node"}, slog.LevelWarn, "not_configured"},
		{"sign-in required", Failed, protocol.NewConfigurationFault(protocol.ConfigurationLoginRequired, "private account"), slog.LevelWarn, "not_configured"},
		{"lost credential", Failed, protocol.NewConfigurationFault(protocol.ConfigurationCredentialMissing, "private account"), slog.LevelError, "not_configured"},
		{"network", Failed, &protocol.Fault{Code: protocol.ErrorCodeUnavailable, Details: &protocol.FaultDetails{Kind: "network"}}, slog.LevelWarn, "unavailable"},
		{"cancelled", Failed, &protocol.Fault{Code: protocol.ErrorCodeCancelled}, slog.LevelWarn, "cancelled"},
		{"local cancellation", Failed, fmt.Errorf("reading: %w", context.Canceled), slog.LevelWarn, "cancelled"},
		{"conflict", Conflict, &protocol.Fault{Code: protocol.ErrorCodeRevisionConflict}, slog.LevelWarn, "revision_conflict"},
		{"conflict shown as failed", Failed, &protocol.Fault{Code: protocol.ErrorCodeRevisionConflict}, slog.LevelWarn, "revision_conflict"},
		{"uncertain", Uncertain, &protocol.Fault{Code: protocol.ErrorCodeOutcomeUnknown}, slog.LevelWarn, "outcome_unknown"},
	} {
		fields = nil
		RecordFailure("desktop", "workspace_action_failed", test.outcome, test.err)
		if fields == nil || severity != test.level || fields["phase"] != logging.Failed || fields["code"] != test.code || fields["operation"] != "workspace_action_failed" {
			t.Fatalf("%s: level %v, fields %v", test.name, severity, fields)
		}
		if test.err != nil && fields["detail"] != test.err.Error() {
			t.Fatalf("%s: the local record lacks the failure's message: %v", test.name, fields)
		}
		remote := logging.Remote(fields)
		if _, leaked := remote["detail"]; leaked || remote["operation"] != "workspace_action_failed" || remote["code"] != test.code {
			t.Fatalf("%s: remote fields %v", test.name, remote)
		}
	}
}

func TestRecordFailureReportRef(t *testing.T) {
	closeLog, err := logging.Install(filepath.Join(t.TempDir(), "profile"), "desktop")
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	var severity slog.Level
	var fields logging.Fields
	logging.SetReport(func(level slog.Level, values logging.Fields) { severity, fields = level, values })
	defer logging.SetReport(nil)
	const ref = "e11525db-c4b2-45ff-9b82-ff23c41f1b15"
	fault := protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: "private path", ReportRef: ref}
	owned := fault
	owned.ReportOwned = true
	incident := owned
	incident.ReportIncident = true
	internalIncident := incident
	internalIncident.Code = protocol.ErrorCodeInternal
	delivered := func(kind string, fault protocol.Fault, completion bool) error {
		var node protocol.NodeID
		controller := client.New(link.NewLocal(node, node, diagnosticHandler{fault: fault, completion: completion}))
		t.Cleanup(func() { _ = controller.Close() })
		_, err := controller.Do(t.Context(), protocol.Command{Kind: kind})
		return err
	}
	offline := incident
	offline.Details = &protocol.FaultDetails{Kind: "network"}
	noRef := incident
	noRef.ReportRef = ""
	if IncidentReference(delivered("write_file", incident, true)) != ref ||
		IncidentReference(delivered("write_file", internalIncident, false)) != ref ||
		IncidentReference(delivered("write_file", owned, true)) != "" ||
		IncidentReference(delivered("write_file", offline, true)) != "" ||
		IncidentReference(delivered("write_file", fault, false)) != "" ||
		IncidentReference(delivered("list_directory", protocol.Fault{Code: protocol.ErrorCodeInternal, ReportRef: ref, ReportOwned: false, ReportIncident: true}, true)) != "" ||
		IncidentReference(delivered("write_file", noRef, true)) != "" ||
		IncidentReference(&link.FaultError{Fault: incident}) != "" {
		t.Fatal("only a delivered, owned, unexpected failure should offer diagnostics")
	}
	for _, test := range []struct {
		name      string
		area      string
		operation string
		err       error
		level     slog.Level
		want      any
	}{
		{"legacy mutation admission", "desktop", "write_file", delivered("write_file", fault, false), slog.LevelWarn, ref},
		{"client completion", "desktop", "write_file", fmt.Errorf("save: %w", delivered("write_file", fault, true)), slog.LevelWarn, ref},
		{"legacy read", "desktop", "provider_query_failed", delivered("discover_models", fault, true), slog.LevelError, ref},
		{"owned read", "desktop", "provider_query_failed", delivered("discover_models", owned, true), slog.LevelWarn, ref},
		{"owned incident", "desktop", "write_file", delivered("write_file", incident, true), slog.LevelWarn, ref},
		{"legacy peer without reference", "desktop", "write_file", delivered("write_file", protocol.Fault{Code: fault.Code}, true), slog.LevelError, nil},
		{"invalid peer reference", "desktop", "write_file", delivered("write_file", protocol.Fault{Code: fault.Code, ReportRef: "private/path", ReportOwned: true}, true), slog.LevelError, nil},
		{"ownership without reference", "desktop", "write_file", delivered("write_file", protocol.Fault{Code: fault.Code, ReportOwned: true}, true), slog.LevelError, nil},
		{"cancelled", "desktop", "write_file", delivered("write_file", protocol.Fault{Code: protocol.ErrorCodeCancelled, ReportRef: ref, ReportOwned: true}, true), slog.LevelWarn, nil},
		{"locally supplied ownership", "desktop", "inspect_git", &owned, slog.LevelError, nil},
		{"plugin fabricated reference", "plugin", "git-error", &link.FaultError{Fault: owned}, slog.LevelError, nil},
		{"plugin standalone", "plugin", "git-error", protocol.Fault{Code: protocol.ErrorCodeNotConfigured}, slog.LevelError, nil},
	} {
		fields = nil
		RecordFailure(test.area, test.operation, Failed, test.err)
		var detail any
		if message := test.err.Error(); message != "" {
			detail = message
		}
		if fields == nil || severity != test.level || fields["area"] != test.area || fields["operation"] != test.operation || fields["report_ref"] != test.want || fields["detail"] != detail {
			t.Errorf("%s: level %v, local fields %v", test.name, severity, fields)
		}
		if safe := logging.Remote(fields); safe["report_ref"] != test.want || safe["detail"] != nil {
			t.Errorf("%s remote fields = %v", test.name, safe)
		}
	}
}

type diagnosticHandler struct {
	link.Handler
	fault      protocol.Fault
	completion bool
}

func (handler diagnosticHandler) Dispatch(context.Context, protocol.NodeID, protocol.Request) (link.Admission, error) {
	if !handler.completion {
		return link.Admission{}, &handler.fault
	}
	completed := make(chan link.Response, 1)
	completed <- link.Response{Fault: &handler.fault}
	close(completed)
	return link.Admission{Completion: completed}, nil
}

func TestRecordRefusalKeepsLocalDiagnostic(t *testing.T) {
	closeLog, err := logging.Install(filepath.Join(t.TempDir(), "profile"), "desktop")
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	var severity slog.Level
	var fields logging.Fields
	logging.SetReport(func(level slog.Level, values logging.Fields) { severity, fields = level, values })
	defer logging.SetReport(nil)
	RecordWarning("desktop", "save_all_documents", nil, slog.String("stage", "preflight"), slog.String("reason_code", "draft_not_saveable"))
	if severity != slog.LevelWarn || fields["phase"] != logging.Failed || fields["stage"] != "preflight" || fields["reason_code"] != "draft_not_saveable" {
		t.Fatalf("read-only draft: level %v, fields %v", severity, fields)
	}
	RecordFailure("desktop", "edit_markdown_source", Failed, nil, slog.String("stage", "map_selection"), slog.String("reason_code", "selection_unmapped"))
	if severity != slog.LevelError || fields["stage"] != "map_selection" || fields["reason_code"] != "selection_unmapped" {
		t.Fatalf("local UI failure: level %v, fields %v", severity, fields)
	}
}

func TestRecordFailureOriginOperationAndStack(t *testing.T) {
	closeLog, err := logging.Install(filepath.Join(t.TempDir(), "profile"), "desktop")
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()

	var fields logging.Fields
	var pcs []uintptr
	logging.SetReportWithTrace(func(_ slog.Level, values logging.Fields, trace []uintptr) {
		fields, pcs = values, trace
	})
	defer logging.SetReportWithTrace(nil)

	// Different command than toast operation -> origin_operation attached and passed to Remote.
	renameErr := client.WithCommand(protocol.Command{Kind: "rename_session"}, logging.WrapStack(errors.New("encode failed")))
	RecordFailure("desktop", "chat_action_failed", Failed, renameErr)
	if fields["origin_operation"] != "rename_session" {
		t.Fatalf("fields = %v, want origin_operation=rename_session", fields)
	}
	if safe := logging.Remote(fields); safe["origin_operation"] != "rename_session" {
		t.Fatalf("remote = %v, want origin_operation=rename_session", safe)
	}
	if len(pcs) == 0 {
		t.Fatal("expected origin stack PCs to reach SetReportWithTrace")
	}

	// Same command as operation -> origin_operation omitted to avoid redundancy.
	fields, pcs = nil, nil
	sameErr := client.WithCommand(protocol.Command{Kind: "write_file"}, errors.New("disk full"))
	RecordFailure("desktop", "write_file", Failed, sameErr)
	if fields["origin_operation"] != nil {
		t.Fatalf("redundant origin_operation emitted: %v", fields)
	}
}
