package live

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestSafeFaultDetail(t *testing.T) {
	if got := safeFaultDetail(nil); got != "" {
		t.Fatalf("nil error detail = %q, want empty", got)
	}
	if got := safeFaultDetail(errors.New("/etc/secret/path: permission denied")); got != "" {
		t.Fatalf("non-protocol error leaked detail: %q", got)
	}
	if got := safeFaultDetail(&protocol.Fault{Code: protocol.ErrorCodeInternal, Message: "  \t\n  "}); got != "" {
		t.Fatalf("whitespace fault detail = %q, want empty", got)
	}

	collapsed := safeFaultDetail(&link.FaultError{Fault: protocol.Fault{
		Code:    protocol.ErrorCodeInvalidRequest,
		Message: "  provider   key\n\tis   invalid  ",
	}})
	if collapsed != "provider key is invalid" {
		t.Fatalf("collapsed detail = %q, want %q", collapsed, "provider key is invalid")
	}

	exact := strings.Repeat("界", 240)
	if got := safeFaultDetail(&protocol.Fault{Code: protocol.ErrorCodeInternal, Message: exact}); got != exact {
		t.Fatalf("exact 240-rune detail length = %d, want 240 unchanged", utf8.RuneCountInString(got))
	}

	over := strings.Repeat("界", 245)
	got := safeFaultDetail(&protocol.Fault{Code: protocol.ErrorCodeInternal, Message: over})
	if utf8.RuneCountInString(got) != 240 || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncated detail = %d runes (suffix=%q), want 240 runes ending with …", utf8.RuneCountInString(got), got[max(0, len(got)-6):])
	}
	want := strings.Repeat("界", 239) + "…"
	if got != want {
		t.Fatalf("truncated detail mismatch")
	}
}

func TestReportKeysRetryDetail(t *testing.T) {
	r := &Runtime{}

	t.Run("failed protocol error shows detail and retry button", func(t *testing.T) {
		shown, retried := false, 0
		err := &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "  upstream   timeout  "}
		window := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			kit.SetPreferences(c, kit.Preferences{ToastSeconds: 3})
			if !shown {
				shown = true
				r.reportKeysRetry(c, err, "provider_save_failed", "provider_revision_changed", "provider_save_unknown", func() { retried++ })
			}
			kit.ToastHost(c)
		}, 600, 400)
		window.SetLocale("en")
		window.Advance(500 * time.Millisecond)

		title := i18n.In("en", "provider_save_failed")
		if !window.HasText(title) || !window.HasText("upstream timeout") {
			t.Fatalf("toast texts = %q, want title %q and detail", window.Texts(), title)
		}
		btn, ok := window.AccessByRole(ui.RoleButton, i18n.In("en", "chat_retry"))
		if !ok {
			t.Fatalf("missing Retry action: %+v", window.AccessAll())
		}
		window.ClickAt(btn.Bounds.X+btn.Bounds.W/2, btn.Bounds.Y+btn.Bounds.H/2)
		window.Advance(200 * time.Millisecond)
		if retried != 1 {
			t.Fatalf("retry ran %d times, want 1", retried)
		}
	})

	t.Run("offline override omits raw detail", func(t *testing.T) {
		shown := false
		err := &protocol.Fault{Code: protocol.ErrorCodeInternal, Message: "resource host is offline"}
		window := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			kit.SetPreferences(c, kit.Preferences{ToastSeconds: 3})
			if !shown {
				shown = true
				r.reportKeysRetry(c, err, "provider_save_failed", "provider_revision_changed", "provider_save_unknown", nil)
			}
			kit.ToastHost(c)
		}, 600, 400)
		window.SetLocale("en")
		window.Advance(500 * time.Millisecond)

		if !window.HasText(i18n.In("en", "resource_offline_action")) {
			t.Fatalf("expected offline action toast, got %q", window.Texts())
		}
		if window.HasText("resource host is offline") {
			t.Fatalf("offline override should not duplicate raw fault message: %q", window.Texts())
		}
	})
}
