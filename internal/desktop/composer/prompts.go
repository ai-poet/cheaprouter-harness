package composer

import (
	"strings"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/egoist/mygo/ui"
)

func (s *State) promptCapsules(c *ui.Context, ctx *Context) {
	if len(ctx.Prompts) == 0 || ctx.Readonly || s.Running || len(ctx.Queue) > 0 || ctx.Outgoing != nil || s.hasInput() {
		return
	}
	ui.Row(c.Key("prompts")).FillWidth().Gap(6).Wrap().Children(func() {
		for _, prompt := range ctx.Prompts {
			prompt = strings.TrimSpace(prompt)
			if prompt == "" {
				continue
			}
			button := kit.SecondaryLook(c, ui.ButtonBase(c.Key(prompt)).Label(prompt)).
				Radius(999).Height(28).MinWidth(0).MaxWidthPercent(100)
			button.Children(func() {
				ui.Text(c, prompt).FontSize(12).MinWidth(0).Shrink(1).SingleLine().Ellipsis("…")
			}).OnClick(func() {
				// The editor may have changed since this frame drew the capsule.
				if !s.hasInput() && !s.Running && !s.pluginEdit.composing {
					s.Draft, s.caret = prompt, utf8.RuneCountInString(prompt)
					s.Focus()
					c.Invalidate()
				}
			})
		}
	})
}
