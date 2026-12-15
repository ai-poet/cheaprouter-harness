package kit

import (
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func TestPageWithWidth(t *testing.T) {
	measure := func(maxWidth float32) float32 {
		t.Helper()
		var got float32
		tt := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			PageWithWidth(c, "page", maxWidth, "Title", "Description", func() {
				el := ui.Box(c.Key("probe")).FillWidth().Height(20)
				if b := el.Bounds(); b.W > 0 {
					got = b.W
				}
			})
		}, 1400, 600)
		tt.Frame()
		tt.Frame()
		return got
	}

	defaultW := measure(0)
	explicitDefaultW := measure(PageWidth)
	wideW := measure(1120)

	if defaultW != explicitDefaultW {
		t.Fatalf("PageWithWidth(0) content width = %v, want PageWidth (%v)", defaultW, explicitDefaultW)
	}
	if wideW <= defaultW {
		t.Fatalf("PageWithWidth(1120) content width = %v, want > default (%v)", wideW, defaultW)
	}
}

func TestDisplayOTP(t *testing.T) {
	t.Run("empty shows six placeholders without text input", func(t *testing.T) {
		tt := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			ui.Column(c).Fill().Padding(20).Children(func() {
				DisplayOTP(c, "digits", "")
			})
		}, 400, 200)
		tt.Frame()

		texts := tt.Texts()
		if len(texts) != 6 {
			t.Fatalf("empty DisplayOTP texts = %q, want 6 placeholders", texts)
		}
		for _, text := range texts {
			if text != "–" {
				t.Fatalf("empty DisplayOTP cell = %q, want –", text)
			}
		}
		for _, item := range tt.AccessAll() {
			if item.Role == ui.RoleTextField {
				t.Fatalf("DisplayOTP registered editable input: %+v", item)
			}
		}
	})

	t.Run("partial and full codes render digits and placeholders", func(t *testing.T) {
		code := "123"
		tt := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			ui.Column(c).Fill().Padding(20).Children(func() {
				DisplayOTP(c, "digits", code)
			})
		}, 400, 200)
		tt.Frame()
		if got := strings.Join(tt.Texts(), ""); got != "123–––" {
			t.Fatalf("partial DisplayOTP = %q, want 123–––", got)
		}

		code = "482910"
		tt.Frame()
		if got := strings.Join(tt.Texts(), ""); got != "482910" {
			t.Fatalf("full DisplayOTP = %q, want 482910", got)
		}
	})
}

func TestRecoverDetail(t *testing.T) {
	t.Run("failed with retry shows detail and runs callback", func(t *testing.T) {
		shown, retried := false, 0
		window := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			SetPreferences(c, Preferences{ToastSeconds: 3})
			if !shown {
				shown = true
				RecoverDetail(c, Failed, "Save failed", "upstream rejected request", func() { retried++ })
			}
			ToastHost(c)
		}, 600, 400)
		window.SetLocale("en")
		window.Advance(500 * time.Millisecond)

		if !window.HasText("Save failed") || !window.HasText("upstream rejected request") {
			t.Fatalf("toast texts = %q, want title and detail", window.Texts())
		}
		btn, ok := window.AccessByRole(ui.RoleButton, i18n.In("en", "chat_retry"))
		if !ok {
			t.Fatalf("missing Retry button: %+v", window.AccessAll())
		}
		window.ClickAt(btn.Bounds.X+btn.Bounds.W/2, btn.Bounds.Y+btn.Bounds.H/2)
		window.Advance(200 * time.Millisecond)
		if retried != 1 {
			t.Fatalf("retry callback ran %d times, want 1", retried)
		}
	})

	t.Run("failed without retry shows detail without button", func(t *testing.T) {
		shown := false
		window := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			SetPreferences(c, Preferences{ToastSeconds: 3})
			if !shown {
				shown = true
				RecoverDetail(c, Failed, "Save failed", "quota exceeded", nil)
			}
			ToastHost(c)
		}, 600, 400)
		window.SetLocale("en")
		window.Advance(500 * time.Millisecond)

		if !window.HasText("Save failed") || !window.HasText("quota exceeded") {
			t.Fatalf("toast texts = %q, want title and detail", window.Texts())
		}
		if _, ok := window.AccessByRole(ui.RoleButton, i18n.In("en", "chat_retry")); ok {
			t.Fatalf("unexpected Retry button when callback is nil")
		}
	})
}
