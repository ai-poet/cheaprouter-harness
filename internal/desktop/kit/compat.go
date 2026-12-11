package kit

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

// StatusPill draws a rounded semantic badge with an optional leading icon
// using Kit's Tone palette tokens. Kept for local CheapRouter callers.
func StatusPill(c *ui.Context, text string, icon *ui.SVG, tone Tone, compact bool) ui.Element {
	p := theme.Of(c)
	fg := tone.color(p)
	bg := fg.Alpha(0.12)
	if tone == Neutral {
		bg = p.Muted
	} else if tone == Caution {
		bg = fg.Alpha(0.14)
	}
	fontSize, iconSize := float32(11), float32(11)
	padV, padH := float32(1), float32(6)
	if compact {
		fontSize, iconSize = 10, 10
		padV, padH = 0, 5
	}
	return ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(3).Padding(padV, padH).Radius(999).Background(bg).Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(iconSize).Shrink(0).TextColor(fg)
		}
		ui.Text(c, text).FontSize(fontSize).FontWeight(500).SingleLine().Shrink(0).TextColor(fg)
	})
}

// StatusIndicator draws an inline semantic status readout (icon + text) with
// no pill fill, pairing color with icon and text. Kept for local CheapRouter callers.
func StatusIndicator(c *ui.Context, text string, icon *ui.SVG, tone Tone, compact bool) ui.Element {
	fg := tone.color(theme.Of(c))
	fontSize, iconSize := float32(11), float32(11)
	if compact {
		fontSize, iconSize = 10, 10
	}
	return ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(3).Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(iconSize).Shrink(0).TextColor(fg)
		}
		ui.Text(c, text).FontSize(fontSize).FontWeight(500).SingleLine().Shrink(0).TextColor(fg)
	})
}

// CodePane keeps a bounded editor with its own scrolling, for sources that
// appear inside a larger scroll surface.
func CodePane(c *ui.Context, text string, height float32, o CodeOptions) ui.Element {
	o.Fill = true
	return Code(c, ui.Column(c).Height(height).Clip(), text, o)
}

// SkeletonTextProps are a SkeletonText's.
type SkeletonTextProps struct {
	Rows      int
	FontSize  float32
	Animation SkeletonAnimation
}

// SkeletonText holds the place of a paragraph that is loading: lines as tall as its text.
func SkeletonText(c *ui.Context, p SkeletonTextProps) ui.Element {
	font := p.FontSize
	if font == 0 {
		font = 14
	}
	rows := max(p.Rows, 1)
	margin := float32(int(font*0.15 + 0.5))
	col := ui.Column(c).FillWidth()
	col.Children(func() {
		for i := range rows {
			line := ui.Column(c.Key(i)).PaddingY(margin)
			if rows > 1 && i == rows-1 {
				line.WidthPercent(66)
			} else {
				line.FillWidth()
			}
			line.Children(func() {
				Skeleton(c, SkeletonProps{Height: float32(int(font*1.3 + 0.5)), Animation: p.Animation})
			})
		}
	})
	return col
}

// SelectRow is a choice among options, shown as labels; *chosen is the option chosen.
func SelectRow(c *ui.Context, key any, title, description string, chosen *string, options []string) bool {
	changed := false
	Row(c, key, title, description, func() {
		var b ui.Element
		b, changed = Select(c.Key("select"), "setting-"+title, title, chosen, options, false)
		b.MinWidth(160)
	})
	return changed
}

// TextRow is a line of text; placeholder may be "".
func TextRow(c *ui.Context, key any, title, description, placeholder string, value *string) ui.Element {
	var input ui.Element
	Row(c, key, title, description, func() {
		input = ui.TextInput(c.Key("input"), value).Label(title).Placeholder(placeholder).Width(240)
	})
	return input
}

// SecretRow is a line of text hidden as it is typed, as an API key.
func SecretRow(c *ui.Context, key any, title, description, placeholder string, value *string) ui.Element {
	var input ui.Element
	Row(c, key, title, description, func() {
		input = ui.TextInput(c.Key("secret"), value).Password().Label(title).Placeholder(placeholder).Width(240)
	})
	return input
}

// NumberRow is a number between lo and hi.
func NumberRow(c *ui.Context, key any, title, description string, value *float64, lo, hi, step float64) bool {
	changed := false
	Row(c, key, title, description, func() {
		changed = ui.NumberInput(c.Key("number"), value, lo, hi, step).Label(title).Width(120).Changed()
	})
	return changed
}

// SliderRow is a number on a slider, its value shown after it by label.
func SliderRow(c *ui.Context, key any, title, description string, value *float64, lo, hi, step float64, label string) bool {
	p := theme.Of(c)
	changed := false
	Row(c, key, title, description, func() {
		changed = ui.StepSlider(c.Key("slider"), value, lo, hi, step).Label(title).Width(200).Changed()
		ui.Text(c, label).FontSize(14).Width(48).TextAlign(ui.End).TextColor(p.MutedForeground)
	})
	return changed
}

// RoleIdenticon is a subagent's mark: its role's avatar when the role has
// one, else its generated Bauhaus mark, muted when not running.
func RoleIdenticon(c *ui.Context, id, avatar string, running bool, size float32) ui.Element {
	return ChildAvatarState(c, id, avatar, size, running)
}

// ButtonRow is a setting acted on with a button: Secondary, or Danger for what removes something.
func ButtonRow(c *ui.Context, key any, title, description, action string, danger bool, onClick func()) {
	Row(c, key, title, description, func() {
		b := Secondary(c.Key("action"), action)
		if danger {
			b = Danger(c.Key("action"), action)
		}
		b.OnClick(onClick)
	})
}
