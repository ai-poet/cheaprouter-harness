package composer

import (
	"maps"
	"slices"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func (s *State) recipientModel(ctx *Context) Model {
	if ctx.BotModel != nil {
		return cardModel(ctx.Models, ctx.BotModel.Model, ctx.DefaultModelLabel)
	}
	if member := s.memberSelection(); member != nil {
		return cardModel(s.controlModels(ctx), member.Model, ctx.DefaultModelLabel)
	}
	m := s.controlModel(s.controlModels(ctx))
	if m.ID == "" {
		return s.displayModel(ctx, m)
	}
	return m
}

func cardModel(models []Model, id, fallback string) Model {
	for _, m := range models {
		if m.ID == id {
			return m
		}
	}
	if id == "" {
		return Model{Name: fallback}
	}
	return Model{ID: id, Name: shortModelName(Model{ID: id}), Unavailable: true}
}

func (s *State) recipientCard(c *ui.Context, ctx *Context, team *Team) {
	p := theme.Of(c)
	bot := ctx.Bot
	name, description := "", ""
	var face func()
	if bot != nil {
		name, description = bot.Name, bot.Description
		face = func() { kit.RoleAvatar(c, bot.ID, bot.Avatar, 48) }
	} else {
		name, description = team.Name, team.Description
		face = func() { teamAvatar(c, *team, 48) }
	}
	m := s.recipientModel(ctx)
	features := s.controlFeatures()
	if ctx.BotModel != nil {
		features = ctx.BotModel.Features
	}
	ui.Column(c.Key("recipient-card")).FillWidth().MinWidth(0).Padding(4, 8).Gap(6).AlignItems(ui.Center).Children(func() {
		face()
		ui.Text(c.Key("recipient-name"), name).FontSize(16).FontWeight(600).MaxWidthPercent(100).SingleLine().Ellipsis("…")
		if description != "" {
			kit.Tooltip(c, ui.Text(c.Key("recipient-description"), description).FontSize(12).FillWidth().MinWidth(0).
				MaxLines(2).TextAlign(ui.Center).TextColor(p.MutedForeground), description)
		}
		if team != nil {
			count := len(team.Members)
			key := "composer_team_members"
			if count == 1 {
				key = "composer_team_member"
			}
			summary := i18n.T(c, key, "count", count)
			if team.Lead != "" {
				summary += " · " + i18n.T(c, "composer_team_lead") + ": " + team.Lead
			}
			ui.Text(c.Key("card-summary"), summary).FontSize(12).MaxWidthPercent(100).SingleLine().Ellipsis("…").TextColor(p.MutedForeground)
			ui.Row(c.Key("card-members")).FillWidth().MinWidth(0).Wrap().Justify(ui.Center).Gap(6).Children(func() {
				if !ctx.FixedTeam {
					memberButton(c, "lead", i18n.T(c, "composer_team_lead"), func() ui.Element { return kit.LeadAvatar(c, member) }, false, s.member == "", func() { s.member = "" })
				}
				for _, role := range team.Members {
					memberButton(c, role.ID, role.Name, func() ui.Element { return kit.RoleAvatar(c, role.ID, role.Avatar, member) },
						role.Overridden, role.ID == s.member, func() { s.member = role.ID })
				}
			})
			for _, role := range team.Members {
				if role.ID == s.member {
					ui.Text(c.Key("card-member-name"), role.Name).FontSize(12).MaxWidthPercent(100).SingleLine().Ellipsis("…").TextColor(p.MutedForeground)
					break
				}
			}
		}
		modelName := modelDisplayName(m)
		if modelName == "" {
			modelName = i18n.T(c, "provider_model_default")
		}
		if ctx.BotModel == nil || ctx.FixedTeam {
			kit.GhostLook(c, ui.ButtonBase(c.Key("card-model")).Label(modelName), false).
				FillWidth().MinWidth(0).Height(32).PaddingX(8).Gap(6).Radius(16).
				Disabled(len(s.controlModels(ctx)) == 0).Children(func() {
				ui.Icon(c, icons.Cpu).FontSize(14).Shrink(0).TextColor(p.MutedForeground)
				ui.Text(c, modelName).FontSize(13).SingleLine().Ellipsis("…").Shrink(1).MinWidth(0)
				ui.Icon(c, icons.ChevronRight).FontSize(12).Shrink(0).TextColor(p.MutedForeground)
			}).OnClick(func() {
				s.layer = layerOptions
			})
		} else {
			ui.Text(c.Key("card-model"), modelName).FontSize(13).MaxWidthPercent(100).SingleLine().Ellipsis("…")
		}
		s.cardSpeed(c, m, features, ctx)
		if !ctx.FixedTeam && bot == nil {
			s.recipientPageButton(c, "change-team", "composer_change_team", icons.Users, func() { s.layer = layerTeams })
		}
	})
}

func (s *State) recipientPageButton(c *ui.Context, id, key string, icon *ui.SVG, click func()) {
	label := i18n.T(c, key)
	kit.GhostLook(c, ui.ButtonBase(c.Key(id)).Label(label), false).MaxWidthPercent(100).Height(28).PaddingX(8).Gap(6).
		Children(func() {
			ui.Icon(c, icon).FontSize(14).Shrink(0)
			ui.Text(c, label).FontSize(12).SingleLine().Shrink(1).MinWidth(0)
		}).OnClick(click)
}

func (s *State) cardSpeed(c *ui.Context, m Model, features map[string]string, ctx *Context) {
	i := slices.IndexFunc(m.Features, func(f Feature) bool { return f.ID == "speed" && len(f.Options) > 0 })
	if i < 0 || m.Unavailable {
		return
	}
	options := m.Features[i].Options
	current := features["speed"]
	if !slices.ContainsFunc(options, func(o FeatureOption) bool { return o.ID == current }) {
		current = ""
	}
	ui.Row(c.Key("card-speed")).FillWidth().MinWidth(0).Wrap().Justify(ui.Center).Gap(4).Children(func() {
		option := func(id, name string) {
			selected := id == current
			kit.GhostLook(c, ui.ButtonBase(c.Key("speed-"+id)).Label(name), selected).AccessSelected(selected).
				Disabled(ctx.BotModel != nil && ctx.SaveBotSpeed == nil).
				MaxWidthPercent(100).Height(28).Radius(14).PaddingX(8).
				Children(func() { ui.Text(c, name).SingleLine().FontSize(12).Shrink(1).MinWidth(0) }).
				OnClick(func() {
					if ctx.SaveBotSpeed != nil {
						ctx.SaveBotSpeed(id)
						return
					}
					if selected {
						return
					}
					next := maps.Clone(features)
					if next == nil {
						next = map[string]string{}
					}
					if id == "" {
						delete(next, "speed")
					} else {
						next["speed"] = id
					}
					s.markMemberOverride()
					s.setControlFeatures(next)
				})
		}
		option("", i18n.T(c, "composer_feature_off"))
		for _, speed := range options {
			name := speed.Name
			switch speed.ID {
			case "fast":
				name = i18n.T(c, "composer_feature_fast")
			case "ultrafast":
				name = i18n.T(c, "composer_feature_ultrafast")
			}
			if name == "" {
				name = speed.ID
			}
			option(speed.ID, name)
		}
	})
}
