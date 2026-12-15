package shell

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

// TestPaneSlotClipsColumnContent keeps a plugin's over-wide navigation from
// drawing over the main column when the sidebar is fully open.
func TestPaneSlotClipsColumnContent(t *testing.T) {
	a := New(preview.Load())
	a.Page = PluginPage
	a.PluginNavigation = func(c *ui.Context) {
		ui.Box(c).Width(340).Height(32).Background(ui.RGB(255, 0, 0))
	}
	open := float32(1)
	tt := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
			a.nav(c, frame{navWidth: 240, nav: open}, theme.Of(c).Background)
			ui.Column(c).Grow(1).MinWidth(0).Background(ui.RGB(255, 255, 255))
		})
	}, 760, 80, opaque)
	for _, k := range []float32{0.95, 1} {
		open = k
		tt.Frame()
		tt.Frame()
		pixel := tt.Image().RGBAAt(280, 16)
		if pixel.R < 200 || pixel.G < 200 || pixel.B < 200 {
			t.Fatalf("open=%v: sidebar content drew into the main column: %v", k, pixel)
		}
	}
}
