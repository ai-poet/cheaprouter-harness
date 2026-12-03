package conversation

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func participant(c *ui.Context, speaker Speaker, end bool) {
	name := speaker.Name
	switch speaker.Kind {
	case "user":
		if name == "" {
			name = i18n.T(c, "conversation_participant_user")
		}
	case "system":
		if name == "" {
			name = i18n.T(c, "conversation_participant_system")
		}
	case "bot":
	default:
		return
	}
	row := ui.Row(c.Key("participant")).FillWidth().Gap(6).AlignItems(ui.Center).TextColor(theme.Of(c).Description())
	if end {
		row.Justify(ui.End)
	}
	row.Children(func() {
		switch speaker.Kind {
		case "bot":
			kit.RoleAvatar(c, speaker.ID, speaker.Portrait, 20)
		case "system":
			ui.Icon(c, icons.Terminal).FontSize(16).Shrink(0)
			if speaker.Name != "" {
				ui.Text(c, i18n.T(c, "conversation_participant_system")).FontSize(12).SingleLine().Shrink(0)
			}
		}
		if name != "" {
			ui.Text(c, name).FontSize(12).SingleLine().Shrink(1).MinWidth(0)
		}
	})
}
