package kit

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

// TestFloatingDepth asserts dark floating panels keep a light top inset rim
// and a contact shadow below, and that the composer fill matches the popover.
func TestFloatingDepth(t *testing.T) {
	var scheme string
	tt := ui.NewTesterWith(func(c *ui.Context) {
		theme.ApplyWithScheme(c, "", scheme, theme.Dark)
		p := theme.Of(c)
		ui.Row(c).Fill().Padding(24).Gap(24).Background(p.Sidebar).Children(func() {
			Floating(c, ui.Box(c).Size(80, 48))
			Raised(p, Frost(c, ui.Box(c).Size(80, 48).Radius(16), RaisedFill(p, SurfaceTint), SurfaceTint))
		})
	}, 232, 96, ui.TesterOptions{})
	for _, sc := range theme.ColorSchemes() {
		scheme = sc.ID
		tt.Frame()
		im := tt.Image()
		at := func(x, y int) int {
			sample := im.RGBAAt(x, y)
			return (int(sample.R) + 2*int(sample.G) + int(sample.B) + 2) / 4
		}
		base := at(6, 48)
		for _, x := range []int{64, 168} {
			top, body, shade := at(x, 24), at(x, 48), at(x, 74)
			if !(top > body && body > base && base > shade) {
				t.Errorf("%q: rim=%d fill=%d pane=%d shadow=%d", scheme, top, body, base, shade)
			}
		}
		if delta := at(64, 48) - at(168, 48); delta < -2 || delta > 2 {
			t.Errorf("%q: panel and composer fills differ by %d", scheme, delta)
		}
	}
}
