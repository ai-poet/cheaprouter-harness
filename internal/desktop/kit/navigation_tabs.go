package kit

import (
	"strconv"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

type NavigationTab struct {
	ID, Label, CloseLabel            string
	Icon                             *ui.SVG
	Closable, CloseDisabled, Loading bool
	// Dot, when set, leads the tab with a status dot in place of Icon, as
	// a session's tab: DotRest a small dim dot, DotInfo the dot of
	// something new, DotWaiting the dot of something in progress.
	Dot NavigationDot
	// Preview sets the title in italics: the tab passes, the next one
	// opened taking its place, until a double click (Keep) keeps it, as a
	// terminal's does.
	Preview bool
}

// NavigationDot is the status dot that leads a tab.
type NavigationDot int

const (
	NoDot NavigationDot = iota
	DotRest
	DotInfo
	DotWaiting
)

type NavigationTabsProps struct {
	Selected, CloseLabel string
	MaxWidth             float32
	Disabled             bool
	Select, Close        func(string)
	// Keep hears a double click on a tab.
	Keep func(string)
	// Move places the dragged tab before or after the target tab.
	Move func(id, target string, after bool)
}

func NavigationTabs(c *ui.Context, tabs []NavigationTab, props NavigationTabsProps) ui.Element {
	width := props.MaxWidth
	if width == 0 {
		width = 240
	}
	// The tabs scroll sideways without a bar, by a touchpad or by a mouse
	// wheel, whose turns move them left and right.
	scroll := ui.ScrollHorizontal(c).FillWidth().Scrollbars(false)
	at := ui.Local(scroll, "navigation-tabs-scroll", func() ui.ScrollState { return ui.ScrollState{} })
	last := ui.Local(scroll, "revealed", func() string { return "" })
	revealed := props.Selected
	for _, tab := range tabs {
		revealed += "\x00" + tab.ID
	}
	reveal := *last != revealed
	if w := scroll.LayoutBounds().W; w > 0 {
		width = min(width, w)
		revealed += "\x00" + strconv.FormatFloat(float64(width), 'g', -1, 32)
		reveal = *last != revealed
		*last = revealed
	}
	scroll.TrackScroll(at).HandleInput(func(ev ui.InputEvent) bool {
		if ev.Kind != ui.InputScroll || ev.DX != 0 || ev.DY == 0 || at.MaxX <= 0 {
			return false
		}
		x := min(max(at.X+ev.DY, 0), at.MaxX)
		if x == at.X {
			return false
		}
		at.X = x
		return true
	})
	return scroll.Children(func() {
		ui.Row(c).Gap(StripGap).AlignItems(ui.Center).Children(func() {
			for index, tab := range tabs {
				active := tab.ID == props.Selected
				if index > 0 {
					StripDivider(c, "divider-"+tab.ID)
				}
				button, hovered := stripTab(c, tab.ID, tab.Label, active, reveal, width)
				if props.Move != nil && !props.Disabled {
					StripTabReorder(c, button, at, tab.ID, props.Move)
				}
				label := tab.CloseLabel
				if label == "" {
					label = props.CloseLabel
				}
				var close func()
				if tab.Closable && !tab.CloseDisabled && props.Close != nil {
					close = func() { props.Close(tab.ID) }
					if !props.Disabled && label != "" {
						button.ContextMenu(func(m *ui.Menu) {
							if m.Item(label).Chosen() {
								close()
							}
						})
					}
				}
				Tooltip(c, button, tab.Label)
				button.Disabled(props.Disabled)
				if tab.Preview {
					button.Italic()
				}
				if tab.Dot == NoDot || tab.Loading {
					button = StripTabBody(c, button, tab.Icon, tab.Label, active, hovered, tab.Loading, label, close)
				} else {
					dot := tab.Dot
					button = StripTabBodyWith(c, button, func() { navigationDot(c, dot) }, tab.Label, active, hovered, label, close)
				}
				if props.Select != nil {
					button.OnClick(func() { props.Select(tab.ID) })
				}
				if props.Keep != nil && button.DoubleClicked() {
					props.Keep(tab.ID)
				}
			}
		})
	})
}

// stripTabDrag is the value a strip tab drags: its strip scope and tab id.
type stripTabDrag[T comparable] struct {
	scope any
	id    T
}

// StripTabReorder makes b a dragged tab of its strip: dragging dims it,
// dropping on another tab moves it before or after that tab, and hovering
// over a target draws a 2 DIP insertion line. scope ties drags to one strip.
func StripTabReorder[T comparable](c *ui.Context, b ui.Element, scope any, id T, move func(source, target T, after bool)) {
	if move == nil {
		return
	}
	drag := stripTabDrag[T]{scope: scope, id: id}
	b.Drag(drag)
	if b.Dragging() {
		b.Opacity(.5)
	}
	x, _, in := b.PointerPosition()
	after := x >= b.Bounds().W/2
	if v, ok := ui.Drop[stripTabDrag[T]](b); ok && in && v.scope == scope && v.id != id {
		move(v.id, id, after)
	}
	if v, ok := ui.DragOver[stripTabDrag[T]](b); ok && in && v.scope == scope && v.id != id {
		ink := theme.Of(c).Primary
		b.DrawOver(func(pt *ui.Painter, r ui.Rect) {
			if after {
				r.X += r.W - 2
			}
			pt.Fill(ui.Rect{X: r.X, Y: r.Y + 4, W: 2, H: r.H - 8}, ink, 1)
		})
	}
}

// navigationDot is a tab's status dot in the slot a session's tab gives its
// mark (sidebar.StatusMark): at rest a small dim dot, else the 8 DIP dot.
func navigationDot(c *ui.Context, dot NavigationDot) {
	ui.Box(c).Size(12, 12).Shrink(0).Center().Children(func() {
		if dot == DotInfo || dot == DotWaiting {
			tone := Info
			if dot == DotWaiting {
				tone = Caution
			}
			ui.Box(c).Size(8, 8).Shrink(0).Radius(4).Background(tone.color(theme.Of(c)))
			return
		}
		ui.Box(c).Size(6, 6).Shrink(0).Radius(3).Background(theme.Of(c).MutedForeground.Alpha(0.45))
	})
}
