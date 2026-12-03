package sidebar

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/egoist/mygo/ui"
)

func directoryRows(c *ui.Context, s *State) {
	var selected *viewmodel.DirectoryContact
	open := s.Sample.OpenDirectory
	if s.Actions != nil {
		open = s.Actions.OpenDirectory
	}
	if s.Actions != nil && s.Actions.DirectoryOf != nil {
		selected = s.Actions.DirectoryOf(s.Selected)
	} else if cv := s.Data.Find(s.Selected); cv != nil {
		selected = cv.Directory
	}
	p := theme.Of(c)
	for _, group := range []struct{ kind, key string }{{"bot", "settings_bots"}, {"team", "settings_teams"}} {
		var rows []viewmodel.DirectoryContact
		for _, contact := range s.Data.Directory {
			if contact.Kind == group.kind {
				rows = append(rows, contact)
			}
		}
		if len(rows) == 0 {
			continue
		}
		section(c, s, group.kind+"s", i18n.T(c, group.key), nil, func() {
			ui.Column(c).Gap(rowGap).Children(func() {
				for _, contact := range rows {
					active := s.Terminal == "" && selected.Matches(&contact)
					canOpen := open != nil
					b := ui.ButtonBase(c.Key([2]string{contact.Node, contact.ID})).Label(contact.Name).
						FillWidth().Height(rowHeight).PaddingX(8).Gap(8).Radius(p.Radius).
						Cursor(ui.CursorPointer).AlignItems(ui.Center).Justify(ui.Start).AccessSelected(active)
					b.Background(p.SidebarItem(active, b.Hovered())).TextColor(p.SidebarForeground)
					b.Children(func() {
						if contact.Kind == "bot" {
							kit.RoleAvatar(c, contact.ID, contact.Avatar, 20)
						} else {
							ui.Icon(c, icons.Users).FontSize(20).Shrink(0)
						}
						ui.Text(c, contact.Name).FontSize(14).SingleLine().Grow(1).Shrink(1).MinWidth(0)
					}).Disabled(!canOpen).OnClick(func() { open(contact, false) })
					if canOpen {
						b.ContextMenu(func(m *ui.Menu) {
							if m.Item(i18n.T(c, "directory_new_chat")).Chosen() {
								open(contact, true)
							}
						})
					}
				}
			})
		})
	}
}
