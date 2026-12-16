package live

import (
	"context"
	"slices"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type botMarketState struct {
	visible  bool
	cancel   context.CancelFunc
	revision uint64
	// Retain the exact digest under inspection even if the catalog refreshes.
	uncertain map[string]protocol.InstallMarketBot
}

func (r *Runtime) showsMarketBots() bool {
	return r.App.Page == shell.MarketPage && r.App.Settings.MarketKind == settings.MarketKindBots
}

func (r *Runtime) marketBotsFrame() {
	state := &r.packages.botMarket
	m := r.App.Settings.Model
	visible := r.showsMarketBots()
	if state.visible != visible {
		state.visible = visible
		if visible {
			r.readMarketBots()
		} else if state.cancel != nil {
			state.cancel()
			state.cancel = nil
			m.MarketBotsLoading = false
		}
	}
	if visible && len(m.MarketBots) != 0 {
		snapshot, revision := r.snapshotAt()
		if revision != state.revision {
			state.revision = revision
			for i := range m.MarketBots {
				row := &m.MarketBots[i]
				row.Action = settings.MarketBotAction(row.BotCatalogEntry, snapshot.Roles)
			}
		}
	}
}

func (r *Runtime) readMarketBots() {
	state := &r.packages.botMarket
	m := r.App.Settings.Model
	if state.cancel != nil {
		state.cancel()
	}
	m.MarketBots = slices.DeleteFunc(m.MarketBots, func(row settings.MarketBot) bool { return !row.Builtin })
	ctx, cancel := context.WithCancel(r.ctx)
	state.cancel, m.MarketBotsLoading = cancel, true
	if !r.async(func() {
		out, err := r.controller.Do(ctx, protocol.Command{Kind: "read_bot_catalog", Data: protocol.ReadBotCatalog{Revalidate: true}})
		r.enqueue(func(*ui.Context) {
			if ctx.Err() != nil {
				return
			}
			cancel()
			state.cancel, m.MarketBotsLoading = nil, false
			listing, valid := detail[protocol.BotCatalogListing](out.Data)
			if !r.showsMarketBots() || err != nil || !valid || out.Kind != "bot_catalog" {
				return
			}
			// The Node merges its builtin listing with any available remote
			// entries. Desktop never needs a remote request or an offline error.
			snapshot, revision := r.snapshotAt()
			state.revision = revision
			locale := r.packageLocale()
			rows := make([]settings.MarketBot, 0, len(listing.Bots))
			for _, entry := range listing.Bots {
				if len(entry.CategoryLabels) == 0 && entry.Category != "" {
					if labels := listing.Categories[entry.Category]; len(labels) > 0 {
						entry.CategoryLabels = labels
					}
				}
				rows = append(rows, settings.MarketBot{
					BotCatalogEntry: entry,
					CategoryLabel:   resolveLocaleLabel(entry.CategoryLabels, locale),
					Action:          settings.MarketBotAction(entry, snapshot.Roles),
				})
			}
			m.MarketBots = rows
		})
	}) {
		cancel()
		state.cancel, m.MarketBotsLoading = nil, false
	}
}

func (r *Runtime) installMarketBot(id, digest string) {
	m := r.App.Settings.Model
	busy := settings.BusyMarketBot + id
	if !r.showsMarketBots() || m.Busy[busy] {
		return
	}
	state := &r.packages.botMarket
	choice, retained := state.uncertain[id]
	if !retained {
		found := false
		for _, row := range m.MarketBots {
			if row.ID == id && row.Digest == digest {
				found = settings.MarketBotAction(row.BotCatalogEntry, r.snapshot().Roles) != "market_installed"
				break
			}
		}
		if !found {
			return
		}
		choice = protocol.InstallMarketBot{BotID: id, Digest: digest}
	}
	m.SetBusy(busy, true)
	r.executeScoped("teams/market-bot/"+id, protocol.Command{Kind: "install_market_bot", Data: choice},
		func(c *ui.Context, _ protocol.Output, err error) {
			r.rememberDiagnostic(err)
			outcome, key := teamOutcome(err), "market_installed"
			switch outcome {
			case kit.Conflict:
				key = "market_bot_conflict"
			case kit.Uncertain:
				key = "role_unknown"
			case kit.Failed:
				key = "role_failed"
			}
			kit.Toast(c, outcome, i18n.T(c, key))
			r.teamsFrame()
			m.SetBusy(busy, false)
			if outcome == kit.Uncertain {
				if state.uncertain == nil {
					state.uncertain = make(map[string]protocol.InstallMarketBot)
				}
				state.uncertain[id] = choice
			} else {
				delete(state.uncertain, id)
			}
			if outcome == kit.Conflict && r.showsMarketBots() {
				r.readMarketBots()
			}
		})
}
