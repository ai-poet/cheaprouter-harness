package settings

import (
	"slices"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type teamTemplateDialog struct {
	open, pending bool
	key           string // retained for retry of the same install
	request       *bool
}

func teamTemplates(c *ui.Context, m *Model) {
	d := &m.teamTemplates
	if !d.open {
		return
	}
	title := i18n.T(c, "team_from_template")
	kit.Dialog(c.Key("team-templates"), &d.open, func() {
		ui.Text(c, title).FontSize(16).FontWeight(600)
		ui.Scroll(c.Key("body")).Grow(1).Shrink(1).Gap(8).Children(func() {
			for _, template := range protocol.TeamTemplates() {
				key := "team_template_" + strings.ReplaceAll(template.Key, "-", "_")
				name, description := i18n.T(c, key), i18n.T(c, key+"_description")
				b := kit.SecondaryLook(c, ui.ButtonBase(c.Key(template.Key)).Label(name)).
					FillWidth().Height(56).Padding(8, 12).Justify(ui.Start).
					Disabled(d.pending || d.key != "" && d.key != template.Key)
				b.Children(func() {
					kit.MediaRow(c, name, description, func() { kit.TeamAvatar(c, template.Key, "", kit.TileSize) }, nil)
					if d.pending && d.key == template.Key {
						kit.Busy(c)
					}
				}).OnClick(func() {
					if !m.Live {
						m.previewInstallTeam(template)
						kit.Toast(c, kit.Done, i18n.T(c, "team_saved"))
						d.open = false
						return
					}
					if m.TeamActions == nil || m.TeamActions.InstallTeam == nil {
						return
					}
					token := new(bool)
					d.pending, d.key, d.request = true, template.Key, token
					m.TeamActions.InstallTeam(template.Key, func(outcome kit.Outcome) {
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
	}).Width(min(560, width(c)-48)).Label(title)
	if d.pending || d.key != "" {
		d.open = true
	}
}

// Preview simulates installation without opening a profile or contacting a Node.
func (m *Model) previewInstallTeam(template protocol.TeamTemplate) {
	if slices.ContainsFunc(m.Teams, func(team preview.Team) bool { return team.Key == template.Key }) {
		return
	}
	team := preview.Team{ID: "template-" + template.Key, Key: template.Key, Name: template.Name, Description: template.Description}
	for _, role := range template.Roles {
		index := slices.IndexFunc(m.Roles, func(r preview.Role) bool { return r.Key == role.Key })
		if index == -1 {
			index = len(m.Roles)
			m.previewInstallBot(role)
		}
		team.Members = append(team.Members, m.Roles[index].ID)
	}
	if len(team.Members) > 0 {
		team.LeadRole = team.Members[0]
	}
	m.Teams = append(m.Teams, team)
}
