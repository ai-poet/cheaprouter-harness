package kit

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

// face draws the legacy team artwork in a rounded square.
func face(c *ui.Context, picture *ui.SVG, fill ui.Color, size float32) ui.Element {
	return ui.Box(c).Size(size, size).Shrink(0).Radius(size / 4).Clip().Background(fill).Children(func() {
		ui.Image(c, picture).Fill().Fit(ui.Contain)
	})
}

// Avatar draws a Bot portrait or the portrait that a legacy avatar maps to.
// It reports false and draws nothing for other icons.
func Avatar(c *ui.Context, avatar string, size float32) (ui.Element, bool) {
	id := protocol.ResolveBotAvatar(avatar)
	if id == "" {
		return ui.Element{}, false
	}
	return botPortrait(c, id, size), true
}

// DefaultAvatar draws the gallery portrait seeded by a role's ID.
func DefaultAvatar(c *ui.Context, id string, size float32) ui.Element {
	return botPortrait(c, protocol.BotAvatarFor(id), size)
}

// LeadAvatar is a team's lead: its own face on the primary color.
func LeadAvatar(c *ui.Context, size float32) ui.Element {
	return face(c, icons.LeadFace(), theme.Of(c).Primary, size)
}

// RoleAvatar draws a role's saved portrait, or the portrait seeded by its ID
// when the saved icon has no portrait.
func RoleAvatar(c *ui.Context, id, avatar string, size float32) ui.Element {
	if picture, ok := Avatar(c, avatar, size); ok {
		return picture
	}
	return DefaultAvatar(c, id, size)
}

// TeamAvatar is how a team shows: its avatar's Shape Grid, or the one its
// ID picks for a team without one. The pictures fill their tile.
func TeamAvatar(c *ui.Context, id, avatar string, size float32) ui.Element {
	picture := icons.TeamAvatar(avatar)
	if picture == nil {
		picture = icons.DefaultTeamAvatar(id)
	}
	return face(c, picture.Face, ui.Color{}, size)
}

// RoleIdenticon is a subagent's mark: its role's avatar when the role has
// one, else its Identicon.
func RoleIdenticon(c *ui.Context, id, avatar string, running bool, size float32) ui.Element {
	if picture, ok := Avatar(c, avatar, size); ok {
		return picture
	}
	return Identicon(c, id, running, size)
}
