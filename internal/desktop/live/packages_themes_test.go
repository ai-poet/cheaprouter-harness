package live

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/node/logging"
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
