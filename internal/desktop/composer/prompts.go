package composer

import (
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

func (s *State) promptCapsules(c *ui.Context, ctx *Context) {
	if len(ctx.Prompts) == 0 || ctx.Readonly || s.Running || len(ctx.Queue) > 0 || ctx.Outgoing != nil || s.hasInput() {
		return
	}
	var capsules []Capsule
	for _, prompt := range ctx.Prompts {
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			continue
		}
		text := prompt
		capsules = append(capsules, Capsule{
			Label: text,
			OnClick: func() {
				// The editor may have changed since this frame drew the capsule.
				if !s.hasInput() && !s.Running && !s.pluginEdit.composing {
					s.Draft, s.caret = text, utf8.RuneCountInString(text)
					s.Focus()
					c.Invalidate()
				}
			},
		})
	}
	if len(capsules) == 0 {
		return
	}
	CapsuleStrip(c.Key("prompts"), capsules)
}
