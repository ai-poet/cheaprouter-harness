package kit

import (
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

// TestNavigationTabsReorder drags the last tab onto the first one's start
// and asserts Move reports the source, target and side.
func TestNavigationTabsReorder(t *testing.T) {
	tabs := []NavigationTab{{ID: "a", Label: "Alpha"}, {ID: "b", Label: "Beta"}, {ID: "c", Label: "Gamma"}}
	var moves [][3]any
	tt := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		ui.Column(c).Fill().Padding(12).Children(func() {
			NavigationTabs(c, tabs, NavigationTabsProps{
				Selected: "a", MaxWidth: 120,
				Move: func(id, target string, after bool) {
					moves = append(moves, [3]any{id, target, after})
				},
			})
		})
	}, 500, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	tt.Frame()
	from, ok := tt.AccessByRole(ui.RoleButton, "Gamma")
	if !ok {
		t.Fatalf("no Gamma tab: %+v", tt.AccessAll())
	}
	to, ok := tt.AccessByRole(ui.RoleButton, "Alpha")
	if !ok {
		t.Fatal("no Alpha tab")
	}
	fx, fy := from.Bounds.X+from.Bounds.W/2, from.Bounds.Y+from.Bounds.H/2
	tx, ty := to.Bounds.X+2, to.Bounds.Y+to.Bounds.H/2
	tt.Press(fx, fy)
	tt.Move(fx+8, fy)
	tt.Frame()
	tt.Move(tx, ty)
	tt.Frame()
	tt.Release(tx, ty)
	tt.Frame()
	tt.Frame()
	if len(moves) == 0 || moves[len(moves)-1] != [3]any{"c", "a", false} {
		t.Fatalf("moves = %v, want c before a", moves)
	}
}

func TestNavigationTabsRevealsSelectedOnResize(t *testing.T) {
	tabs := []NavigationTab{{ID: "a", Label: "Alpha"}, {ID: "b", Label: "Beta"}, {ID: "c", Label: "Gamma"}}
	width := float32(600)
	tt := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		ui.Row(c).Fill().Children(func() {
			ui.Column(c).Width(width).Children(func() {
				NavigationTabs(c, tabs, NavigationTabsProps{Selected: "c", MaxWidth: 600, Select: func(string) {}})
			})
		})
	}, 600, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	tt.Frame()
	tt.Frame()
	width = 160
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	tab, ok := tt.AccessByRole(ui.RoleButton, "Gamma")
	if !ok {
		t.Fatal("no Gamma tab")
	}
	if tab.Offscreen || tab.Bounds.X < 0 || tab.Bounds.X+tab.Bounds.W > 160.5 {
		t.Fatalf("selected tab not revealed after resize: %+v (offscreen=%v)", tab.Bounds, tab.Offscreen)
	}
}
