package settings

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

const (
	MarketKindBots = 3
	BusyMarketBot  = "market-bot/"
)

type MarketBot struct {
	protocol.BotCatalogEntry
	CategoryLabel string
	Action        string
}

// MarketBotAction compares catalog provenance, not mutable Bot names or keys.
func MarketBotAction(entry protocol.BotCatalogEntry, roles []protocol.RoleProfile) string {
	installed := false
	for _, role := range roles {
		origin := role.Catalog
		if origin == nil || origin.ID != entry.ID {
			continue
		}
		installed = true
		if origin.Digest == entry.Digest || role.Source != nil {
			return MarketAction(true, false)
		}
	}
	return MarketAction(installed, installed)
}

func (bot MarketBot) text(locale string) (name, description string) {
	name, description = bot.Name, bot.Description
	if bot.Builtin {
		key := "bot_template_" + bot.ID
		if text := i18n.In(locale, key); text != key {
			name = text
		}
		key += "_description"
		if text := i18n.In(locale, key); text != key {
			description = text
		}
	}
	return name, description
}

func (bot MarketBot) matches(query, name, description string, installedOnly bool) bool {
	return (!installedOnly || bot.Action != "market_install") && marketMatch(query, name+" "+description+" "+bot.ID)
}

func marketBots(c *ui.Context, m *Model) {
	if m.MarketBotsLoading && len(m.MarketBots) == 0 {
		marketSkeleton(c)
		return
	}
	type card struct {
		bot               MarketBot
		name, description string
	}
	catID := m.MarketBotCategory
	if catID != "" && !hasCategoryOption(extractBotCategories(c, m.MarketBots), catID) {
		catID = ""
		m.MarketBotCategory = ""
	}
	var shown []card
	for _, bot := range m.MarketBots {
		if catID != "" && bot.Category != catID {
			continue
		}
		name, description := bot.text(c.Locale())
		if bot.matches(m.MarketQuery, name, description, m.MarketInstalled) {
			shown = append(shown, card{bot, name, description})
		}
	}
	if len(shown) == 0 {
		kit.Result(c, kit.ResultProps{Icon: icons.Bot, Title: i18n.T(c, "market_no_bots"), Card: true})
		return
	}
	kit.Grid(c, func() {
		for _, row := range shown {
			bot := row.bot
			var install func()
			if m.PackageActions != nil && m.PackageActions.MarketBot != nil {
				install = func() { m.PackageActions.MarketBot(bot.ID, bot.Digest) }
			} else if !m.Live {
				install = func() {
					for i := range m.MarketBots {
						if m.MarketBots[i].ID != bot.ID || m.MarketBots[i].Action != "market_install" {
							continue
						}
						for _, template := range protocol.BotTemplates() {
							if template.Key == bot.ID {
								m.previewInstallBot(template)
								m.MarketBots[i].Action = "market_installed"
								kit.Toast(c, kit.Done, i18n.T(c, "market_installed"))
								return
							}
						}
					}
				}
			}
			marketCard(c, bot.ID, row.name, row.description, func() {
				kit.RoleAvatar(c, bot.ID, bot.Avatar, kit.TileSize)
			}, bot.Action, m.Busy[BusyMarketBot+bot.ID], nil, install)
		}
	})
}

func previewMarketBots() []MarketBot {
	var rows []MarketBot
	for _, template := range protocol.BotTemplates() {
		entry := protocol.BotCatalogEntry{
			ID: template.Key, Name: template.Name, Description: template.Description, Builtin: true,
			Avatar: template.Appearance.Icon,
		}
		rows = append(rows, MarketBot{BotCatalogEntry: entry, Action: "market_install"})
	}
	return rows
}
