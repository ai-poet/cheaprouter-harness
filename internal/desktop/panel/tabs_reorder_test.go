package panel

import (
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/egoist/mygo/ui"
)

func TestMoveTab(t *testing.T) {
	s := New(&viewmodel.Workspace{})
	a, b, c := Tab{Terminal, "1"}, Tab{Browser, "2"}, Tab{Terminal, "3"}
	s.Tabs, s.Active = []Tab{a, b, c}, b
	s.MoveTab(c, a, false)
	if want := []Tab{c, a, b}; !slices.Equal(s.Tabs, want) || s.Active != b {
		t.Fatalf("move c before a: %v active %v", s.Tabs, s.Active)
	}
	s.MoveTab(c, b, true)
	if want := []Tab{a, b, c}; !slices.Equal(s.Tabs, want) {
		t.Fatalf("move c after b: %v", s.Tabs)
	}
	s.MoveTab(a, a, true)
	s.MoveTab(a, Tab{Terminal, "missing"}, true)
	if want := []Tab{a, b, c}; !slices.Equal(s.Tabs, want) {
		t.Fatalf("no-op moves changed order: %v", s.Tabs)
	}
}

func TestTabDragDoesNotCrossMount(t *testing.T) {
	s := New(preview.Load().Workspace)
	first, last := Tab{Files, "a.go"}, Tab{Files, "c.go"}
	s.Mount([]Tab{first, last}, first, false)
	tt := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		ui.Row(c).Fill().Padding(12).Children(func() { Strip(c, s, nil, kit.KeyText) })
	}, 600, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	tt.Frame()
	from, ok := tt.AccessByRole(ui.RoleButton, "c.go")
	if !ok {
		t.Fatalf("no c.go tab: %q", tt.Texts())
	}
	to, ok := tt.AccessByRole(ui.RoleButton, "a.go")
	if !ok {
		t.Fatal("no a.go tab")
	}
	fx, fy := from.Bounds.X+from.Bounds.W/2, from.Bounds.Y+from.Bounds.H/2
	tx, ty := to.Bounds.X+2, to.Bounds.Y+to.Bounds.H/2
	tt.Press(fx, fy)
	tt.Move(fx+8, fy)
	tt.Frame()
	tt.Move(tx, ty)
	tt.Frame()
	other := Tab{Files, "other.go"}
	s.Mount([]Tab{first, last, other}, first, false)
	tt.Frame()
	tt.Release(tx, ty)
	tt.Frame()
	if want := []Tab{first, last, other}; !slices.Equal(s.Tabs, want) {
		t.Fatalf("drag from previous mount changed tabs: %v, want %v", s.Tabs, want)
	}
}
