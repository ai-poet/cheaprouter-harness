package sidebar

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func botRows(c *ui.Context, s *State) {
	if len(s.Data.Bots) == 0 {
		return
	}
	p := theme.Of(c)
	section(c, s, "bots", i18n.T(c, "settings_bots"), nil, func() {
		ui.Column(c).Gap(rowGap).Children(func() {
			var selected string
			if cv := s.Data.Find(s.Selected); cv != nil && cv.Bot != nil {
				selected = cv.Bot.ID
			}
			for _, bot := range s.Data.Bots {
				active := selected == bot.ID
				b := ui.ButtonBase(c.Key(bot.ID)).Label(bot.Name).FillWidth().Height(rowHeight).PaddingX(8).Gap(8).
					Radius(p.Radius).Cursor(ui.CursorPointer).AlignItems(ui.Center).Justify(ui.Start).AccessSelected(active)
				b.Background(p.SidebarItem(active, b.Hovered())).TextColor(p.SidebarForeground)
				b.Children(func() {
					kit.RoleAvatar(c, bot.ID, bot.Avatar, 20)
					ui.Text(c, bot.Name).FontSize(14).SingleLine().Grow(1).Shrink(1).MinWidth(0)
				}).Disabled(s.Actions == nil || s.Actions.OpenBot == nil).OnClick(func() { s.Actions.OpenBot(bot.ID) })
			}
		})
	})
}
