package live

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/node/logging"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestThemeReportStageAndReason(t *testing.T) {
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

	r := &Runtime{}
	runReport := func(installErr error) {
		shown := false
		tester := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			kit.SetPreferences(c, kit.Preferences{ToastSeconds: 3})
			if !shown {
				shown = true
				r.themeReport(c, installErr, "appearance_import_done", "appearance_save_failed", "appearance_save_uncertain")
			}
			kit.ToastHost(c)
		}, 400, 240)
		tester.SetLocale("en")
		tester.Frame()
	}

	// Bad digest -> stage=verify_digest, reason=checksum_mismatch, code=invalid_request.
	validSnap, err := theme.ReadSnapshot(t.Context(), "../../../themes/great-sage")
	if err != nil {
		t.Fatal(err)
	}
	profile := theme.NewProfile(filepath.Join(t.TempDir(), "themes"))
	bad := validSnap
	bad.Digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	err = profile.Install(t.Context(), bad, nil)
	runReport(err)
	if fields["operation"] != "appearance_save_failed" || fields["stage"] != "verify_digest" || fields["reason"] != "checksum_mismatch" || fields["code"] != "invalid_request" {
		t.Fatalf("digest mismatch report = %v", fields)
	}
	if len(pcs) == 0 {
		t.Fatal("expected stack PCs from theme.Profile.Install")
	}
	remote := logging.Remote(fields)
	if remote["stage"] != "verify_digest" || remote["reason"] != "checksum_mismatch" || remote["detail"] != nil {
		t.Fatalf("remote fields = %v", remote)
	}

	// Occupied root path -> stage=create_profile, code=internal.
	occupiedRoot := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(occupiedRoot, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	fields, pcs = nil, nil
	err = theme.NewProfile(occupiedRoot).Install(t.Context(), validSnap, nil)
	runReport(err)
	if fields["stage"] != "create_profile" || fields["code"] != "internal" || len(pcs) == 0 {
		t.Fatalf("create_profile report = %v (pcs=%d)", fields, len(pcs))
	}
}

func TestThemeReportPreservesProtocolFaultsAndSanitizesLocalErrors(t *testing.T) {
	closeLog, err := logging.Install(filepath.Join(t.TempDir(), "profile"), "desktop")
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()

	var severity slog.Level
	var fields logging.Fields
	logging.SetReport(func(level slog.Level, values logging.Fields) {
		severity, fields = level, values
	})
	defer logging.SetReport(nil)

	r := &Runtime{}
	runExportReport := func(reportErr error) *ui.Tester {
		severity, fields = 0, nil
		shown := false
		tester := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			kit.SetPreferences(c, kit.Preferences{ToastSeconds: 3})
			if !shown {
				shown = true
				r.themeReport(c, reportErr, "appearance_export_done", "appearance_export_failed", "directory_outcome_unknown")
			}
			kit.ToastHost(c)
		}, 600, 320)
		tester.SetLocale("en")
		tester.Advance(300 * time.Millisecond)
		return tester
	}

	t.Run("preserves fileActionFault OutcomeUnknown on export publication", func(t *testing.T) {
		err := fileActionFault(protocol.ErrorCodeOutcomeUnknown, "download publication could not be confirmed")
		window := runExportReport(err)
		wantToast := i18n.In("en", "directory_outcome_unknown")
		if !window.HasText(wantToast) {
			t.Fatalf("toast texts = %q, want %q", window.Texts(), wantToast)
		}
		if window.HasText(i18n.In("en", "appearance_export_failed")) {
			t.Fatalf("OutcomeUnknown downgraded to ordinary export failure toast: %q", window.Texts())
		}
		if severity != slog.LevelWarn || fields["code"] != string(protocol.ErrorCodeOutcomeUnknown) {
			t.Fatalf("severity=%v fields=%v, want WARN outcome_unknown", severity, fields)
		}
	})

	t.Run("preserves wrapped and joined fileActionFault RevisionConflict", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{
				name: "wrapped",
				err:  fmt.Errorf("publish export: %w", fileActionFault(protocol.ErrorCodeRevisionConflict, "download destination changed")),
			},
			{
				name: "joined",
				err:  errors.Join(errors.New("cleanup note"), fileActionFault(protocol.ErrorCodeRevisionConflict, "download destination changed")),
			},
			{
				name: "value_fault",
				err:  fmt.Errorf("direct value: %w", protocol.Fault{Code: protocol.ErrorCodeRevisionConflict, Message: "download destination changed"}),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				window := runExportReport(tc.err)
				wantToast := i18n.In("en", "appearance_export_failed")
				if !window.HasText(wantToast) {
					t.Fatalf("toast texts = %q, want %q", window.Texts(), wantToast)
				}
				// Conflict outcome does not render raw detail description as a generic failed toast.
				if window.HasText("download destination changed") {
					t.Fatalf("conflict outcome rendered failed detail text: %q", window.Texts())
				}
				if severity != slog.LevelWarn || fields["code"] != string(protocol.ErrorCodeRevisionConflict) {
					t.Fatalf("severity=%v fields=%v, want WARN revision_conflict", severity, fields)
				}
			})
		}
	})

	t.Run("unclassified local error uses fixed safe copy without leaking path", func(t *testing.T) {
		const secretPath = "/Users/alice/private-vault/exported-theme.zip"
		window := runExportReport(errors.New("write " + secretPath + ": input/output error"))
		for _, text := range window.Texts() {
			if strings.Contains(text, secretPath) || strings.Contains(text, "private-vault") {
				t.Fatalf("toast leaked local path: %q", window.Texts())
			}
		}
		if !window.HasText(i18n.In("en", "appearance_export_failed")) || !window.HasText("theme operation failed") {
			t.Fatalf("toast texts = %q, want title and fixed safe detail", window.Texts())
		}
		if severity != slog.LevelError || fields["code"] != string(protocol.ErrorCodeInternal) {
			t.Fatalf("severity=%v fields=%v, want ERROR internal", severity, fields)
		}
		if detail, _ := fields["detail"].(string); strings.Contains(detail, secretPath) {
			t.Fatalf("diagnostic detail leaked local path: %q", detail)
		}
	})

	t.Run("context.Canceled stays warning without raw error detail", func(t *testing.T) {
		window := runExportReport(fmt.Errorf("export aborted: %w", context.Canceled))
		for _, text := range window.Texts() {
			if strings.Contains(text, "context canceled") || strings.Contains(text, "export aborted") {
				t.Fatalf("cancelled operation leaked raw detail: %q", window.Texts())
			}
		}
		if severity != slog.LevelWarn || fields["code"] != string(protocol.ErrorCodeCancelled) {
			t.Fatalf("severity=%v fields=%v, want WARN cancelled", severity, fields)
		}
	})
}
