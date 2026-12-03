package settings

import (
	"strconv"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type botTemplateDialog struct {
	open    bool
	pending bool
	key     string // retained for receipt inspection after an uncertain install
	request *bool
}

// EditBot opens the same editor as the roster's Edit action.
func (m *Model) EditBot(id string) {
	if r := m.role(id); r != nil && !r.DelegationPreset && !r.ConfigurationReadOnly && !m.roleEdit.open {
		m.roleEdit = roleEditor{open: true, bot: true, role: *r}
		if actions := m.BotMemoryActions; actions != nil && actions.Read != nil {
			m.roleEdit.memory = &botNotebook{role: id, actions: actions}
		}
	}
}

func bots(c *ui.Context, m *Model) {
	t := func(key string) string { return i18n.T(c, key) }
	canSave := !m.Live || m.TeamActions != nil && m.TeamActions.SaveRole != nil
	canInstall := !m.Live || m.TeamActions != nil && m.TeamActions.InstallBot != nil
	var listed []viewmodel.Role
	for _, role := range m.Roles {
		if !role.DelegationPreset {
			listed = append(listed, role)
		}
	}
	start := func() { m.botTemplates.open = true }
	ui.Column(c.Key("bots")).Gap(16).Children(func() {
		ui.Row(c.Key("actions")).Gap(8).Wrap().Justify(ui.End).Children(func() {
			if len(listed) > 0 {
				kit.Secondary(c.Key("templates"), t("bot_from_template")).Disabled(!canInstall).OnClick(start)
			}
			kit.Primary(c.Key("new"), t("bot_new"), !canSave).OnClick(func() {
				m.roleEdit = roleEditor{open: true, bot: true}
			})
		})
		if len(listed) == 0 {
			kit.Result(c, kit.ResultProps{Icon: icons.Bot, Title: t("bots_empty"), Card: true, Extra: func() {
				kit.Secondary(c.Key("templates"), t("bot_from_template")).Disabled(!canInstall).OnClick(start)
			}})
			return
		}
		kit.Card(c, func() {
			for _, role := range listed {
				kit.Entry(c, role.ID, func() {
					kit.MediaRow(c, role.Name, role.Description, func() { kit.RoleAvatar(c, role.ID, role.Avatar, kit.TileSize) }, nil)
				}, nil, func() {
					if role.ConfigurationReadOnly {
						kit.Tag(c, t("configuration_follow_from_source"))
						return
					}
					kit.Action(c.Key("edit"), icons.Pencil, t("settings_edit"), false).
						Disabled(!canSave).OnClick(func() { m.EditBot(role.ID) })
					kit.Action(c.Key("delete"), icons.Trash, t("settings_delete"), false).
						Disabled(m.Live && (m.TeamActions == nil || m.TeamActions.RemoveRole == nil)).
						OnClick(func() { m.roleRemoving = role.ID })
				})
			}
		})
	})
	botTemplates(c, m)
	roleDialog(c, m)
	confirmRoleRemoval(c, m, "bot_delete_prompt")
}

func botTemplates(c *ui.Context, m *Model) {
	d := &m.botTemplates
	if !d.open {
		return
	}
	title := i18n.T(c, "bot_from_template")
	kit.Dialog(c.Key("bot-templates"), &d.open, func() {
		ui.Text(c, title).FontSize(16).FontWeight(600)
		ui.Column(c.Key("body")).Gap(8).Children(func() {
			for _, template := range protocol.BotTemplates() {
				name := i18n.T(c, "bot_template_"+template.Key)
				b := kit.SecondaryLook(c, ui.ButtonBase(c.Key(template.Key)).Label(name)).FillWidth().Height(56).Padding(8, 12).
					Justify(ui.Start).Disabled(d.pending || d.key != "" && d.key != template.Key)
				b.Children(func() {
					kit.MediaRow(c, name, i18n.T(c, "bot_template_"+template.Key+"_description"), func() {
						avatar := ""
						if template.Appearance != nil {
							avatar = template.Appearance.Icon
						}
						kit.RoleAvatar(c, template.Key, avatar, kit.TileSize)
					}, nil)
					if d.pending && d.key == template.Key {
						kit.Busy(c)
					}
				}).OnClick(func() {
					if !m.Live {
						m.previewInstallBot(template)
						kit.Toast(c, kit.Done, i18n.T(c, "bot_created"))
						d.open = false
						return
					}
					if m.TeamActions == nil || m.TeamActions.InstallBot == nil {
						return
					}
					token := new(bool)
					d.pending, d.key, d.request = true, template.Key, token
					m.TeamActions.InstallBot(template.Key, func(outcome kit.Outcome) {
						if d.request != token {
							return
						}
						d.pending = false
						if outcome != kit.Uncertain {
							d.key = ""
						}
						if outcome == kit.Done {
							d.open = false
						}
					})
				})
			}
		})
		kit.Secondary(c.Key("cancel"), i18n.T(c, "settings_cancel")).AlignSelf(ui.End).
			Disabled(d.pending || d.key != "").OnClick(func() { d.open = false })
	}).Width(min(460, width(c)-48)).Label(title)
	if d.pending || d.key != "" {
		d.open = true
	}
}

func (m *Model) previewInstallBot(template protocol.RoleProfile) {
	taken := map[string]bool{}
	for _, role := range m.Roles {
		taken[role.Key] = true
	}
	key := template.Key
	for suffix := 2; taken[key]; suffix++ {
		key = template.Key + "-" + strconv.Itoa(suffix)
	}
	role := viewmodel.Role{ID: key, Key: key, Name: template.Name, Description: template.Description,
		Instructions: template.Instructions, ReadOnly: template.ReadOnly}
	if template.Appearance != nil {
		role.Avatar = template.Appearance.Icon
	}
	m.Roles = append(m.Roles, role)
}
