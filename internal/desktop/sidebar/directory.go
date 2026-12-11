package sidebar

import (
	"strings"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/egoist/mygo/ui"
)

// formatBotTimestamp formats a directory contact's latest activity time
// adapted from upstream modules/bot/desktop/sidebar.go: "15:04" today,
// localized "Yesterday" yesterday, or "01/02" earlier.
func formatBotTimestamp(c *ui.Context, t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.Local()
	now = now.Local()
	ty, tm, td := t.Date()
	ny, nm, nd := now.Date()
	if ty == ny && tm == nm && td == nd {
		return t.Format("15:04")
	}
	yy, ym, yd := now.AddDate(0, 0, -1).Date()
	if ty == yy && tm == ym && td == yd {
		return i18n.T(c, "bot_yesterday")
	}
	return t.Format("01/02")
}

// latestDirectoryConversation returns the most recently updated live
// conversation associated with contact so the sidebar contact card reflects
// real running/waiting state, timestamp, and preview copy.
func (s *State) latestDirectoryConversation(contact viewmodel.DirectoryContact) *preview.Conversation {
	var best *preview.Conversation
	s.each(func(cv *preview.Conversation) {
		if cv == nil || cv.Archived || !cv.Directory.Matches(&contact) {
			return
		}
		if best == nil || cv.Updated.After(best.Updated) {
			best = cv
		}
	})
	return best
}

func renderDirectoryAvatar(c *ui.Context, contact viewmodel.DirectoryContact, size float32, motion kit.BotMotion) {
	if contact.Kind == "team" {
		if contact.Avatar != "" {
			kit.TeamAvatar(c, contact.ID, contact.Avatar, size)
			return
		}
		kit.SquadAvatarMoving(c, contact.ID, nil, size, motion)
		return
	}
	avatar := contact.Avatar
	if avatar == "" {
		avatar = kit.BotAvatarFor(contact.ID)
	}
	kit.BotAvatarMoving(c, avatar, size, motion)
}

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
	pal := theme.Of(c)
	now := preview.Now
	if s.Actions != nil {
		now = c.Now()
	}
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
					ct := contact
					active := s.Terminal == "" && selected.Matches(&ct)
					canOpen := open != nil
					latest := s.latestDirectoryConversation(ct)
					running := latest != nil && latest.Status == preview.Running
					waiting := latest != nil && latest.Status == preview.Waiting

					row := ui.ButtonBase(c.Key([2]string{ct.Node, ct.ID})).Label(ct.Name).
						FillWidth().Padding(6, 8).Gap(10).Radius(pal.RadiusLg).
						AlignItems(ui.Center).Justify(ui.Start).Cursor(ui.CursorPointer).
						AccessSelected(active)
					hovered := row.Hovered()
					row.Background(pal.SidebarItem(active, hovered))
					under := pal.Sidebar
					if under.A < 255 {
						under = pal.Background
					}
					switch {
					case active:
						under = under.Mix(pal.SidebarForeground, 0.11)
					case hovered:
						under = under.Mix(pal.SidebarForeground, 0.06)
					}
					row.Children(func() {
						motion := kit.BotIdle
						switch {
						case running:
							motion = kit.BotWorking
						case waiting:
							motion = kit.BotUnread
						}
						ui.Box(c.Key("avatar-wrap")).Size(34, 34).Shrink(0).Children(func() {
							renderDirectoryAvatar(c, ct, 34, motion)
							switch {
							case waiting:
								ui.Box(c.Key("wait-badge")).Size(10, 10).Radius(5).
									Background(pal.Warning).Border(1.5, under).
									Absolute().Top(-1).Right(-1)
							case running:
								ui.Box(c.Key("run-badge")).Size(10, 10).Radius(5).
									Background(pal.Primary).Border(1.5, under).
									Absolute().Top(-1).Right(-1)
							}
						})
						ui.Column(c.Key("meta")).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Row(c.Key("top-line")).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
								nameColor := pal.SidebarForeground
								if active {
									nameColor = pal.SidebarAccentForeground
								}
								ui.Text(c.Key("name"), ct.Name).FontSize(kit.RowFont).
									TextColor(nameColor).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
								if latest != nil {
									if ts := formatBotTimestamp(c, latest.Updated, now); ts != "" {
										ui.Text(c.Key("ts"), ts).FontSize(kit.CaptionFont).FontFeatures("tnum").
											TextColor(pal.SecondaryInk()).SingleLine().Shrink(0)
									}
								}
							})
							previewText := i18n.T(c, "bot_chat_start_hint")
							if latest != nil {
								if title := strings.TrimSpace(Title(c, latest)); title != "" {
									previewText = title
								}
							}
							previewColor := pal.Description()
							if waiting || running {
								previewColor = pal.HeadingInk()
							}
							ui.Text(c.Key("preview"), previewText).FontSize(kit.CaptionFont).
								TextColor(previewColor).SingleLine().Ellipsis("…")
						})
					}).Disabled(!canOpen).OnClick(func() { open(ct, false) })
					if canOpen {
						row.ContextMenu(func(m *ui.Menu) {
							if m.Item(i18n.T(c, "directory_new_chat")).Chosen() {
								open(ct, true)
							}
						})
					}
				}
			})
		})
	}
}
