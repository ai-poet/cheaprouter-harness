package settings

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestMarketBotCatalogAction(t *testing.T) {
	entry := protocol.BotCatalogEntry{ID: "explore", Version: "1.2.0", Digest: "current"}
	role := func(id, version, digest string) protocol.RoleProfile {
		return protocol.RoleProfile{Key: "renamed", Catalog: &protocol.RoleCatalogOrigin{ID: id, Version: version, Digest: digest}}
	}
	older := role(entry.ID, "1.1.0", "older")
	current := role(entry.ID, "1.2.0", entry.Digest)
	followed := older
	followed.Source = &protocol.ConfigurationOrigin{}
	for _, tc := range []struct {
		name  string
		roles []protocol.RoleProfile
		want  string
	}{
		{"same key without provenance", []protocol.RoleProfile{{Key: entry.ID}}, "market_install"},
		{"unrelated catalog origin", []protocol.RoleProfile{role("another", "1.2.0", entry.Digest)}, "market_install"},
		{"renamed but current", []protocol.RoleProfile{current}, "market_installed"},
		{"older", []protocol.RoleProfile{older}, "market_update"},
		{"followed role is not editable", []protocol.RoleProfile{followed}, "market_installed"},
		{"current alongside older", []protocol.RoleProfile{older, current}, "market_installed"},
		{"same version different verified digest", []protocol.RoleProfile{role(entry.ID, "1.2.0", "different")}, "market_update"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MarketBotAction(entry, tc.roles); got != tc.want {
				t.Fatalf("action = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMarketBotCatalogSearch(t *testing.T) {
	bot := MarketBot{BotCatalogEntry: protocol.BotCatalogEntry{
		ID: "explore", Name: "Raw name", Description: "Raw description", Builtin: true,
	}, Action: "market_install"}
	name, description := bot.text("zh-CN")
	if name != i18n.In("zh-CN", "bot_template_explore") || name == bot.Name || description == bot.Description {
		t.Fatalf("builtin text did not use the template locale: %q, %q", name, description)
	}
	for _, query := range []string{"", "  ExPLOrE ", name, description} {
		if !bot.matches(query, name, description, false) {
			t.Fatalf("did not match query %q", query)
		}
	}
	if bot.matches("non-matching query", name, description, false) || bot.matches(name, name, description, true) {
		t.Fatal("unrelated query or installed-only filter did not hide the row")
	}
	bot.Action = "market_update"
	if !bot.matches(name, name, description, true) {
		t.Fatal("the installed-only filter hid an update")
	}
	bot.Builtin = false
	if gotName, gotDesc := bot.text("zh-CN"); gotName != bot.Name || gotDesc != bot.Description {
		t.Fatalf("remote text was overridden: %q, %q", gotName, gotDesc)
	}
}

func TestMarketBotInstallCard(t *testing.T) {
	en := func(key string) string { return i18n.In("en", key) }
	m := &Model{Live: true, MarketKind: MarketKindBots, MarketBotsLoading: true}
	var installedID, installedDigest string
	m.PackageActions = &PackageActions{MarketBot: func(id, digest string) {
		installedID, installedDigest = id, digest
		m.SetBusy(BusyMarketBot+id, true)
	}}
	s := &State{Model: m}
	tt := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		MarketPage(c, s)
	}, 900, 600)
	tt.SetLocale("en")
	tt.Frame()
	if tt.HasText(en("market_no_bots")) {
		t.Fatal("market is loading, not empty")
	}
	m.MarketBotsLoading = false
	m.MarketBots = []MarketBot{{BotCatalogEntry: protocol.BotCatalogEntry{
		ID: "reviewer", Name: "Reviewer", Description: "Review edits", Digest: "selected",
	}, Action: "market_install"}}
	tt.Frame()
	clickButton(t, tt, en("market_install"))
	if installedID != "reviewer" || installedDigest != "selected" {
		t.Fatalf("install selected %q with digest %q", installedID, installedDigest)
	}
	if !findButton(t, tt, en("market_install")).Disabled {
		t.Fatal("pending install can be clicked again")
	}
	m.SetBusy(BusyMarketBot+installedID, false)
	m.MarketBots[0].Action = "market_installed"
	tt.Frame()
	if !findButton(t, tt, en("market_installed")).Disabled {
		t.Fatal("installed Bot can be installed again")
	}
}

func TestMarketDynamicCategoriesForBotsAndPlugins(t *testing.T) {
	// Bots: custom categories extracted directly from list, absent legacy categories hidden.
	mb := &Model{
		Live:       true,
		MarketKind: MarketKindBots,
		MarketBots: []MarketBot{
			{BotCatalogEntry: protocol.BotCatalogEntry{ID: "copy-bot", Version: "1.0.0", Category: "writing", Name: "Copy Bot", Description: "Writes articles."}, CategoryLabel: "写作", Action: "market_install"},
			{BotCatalogEntry: protocol.BotCatalogEntry{ID: "office-bot", Version: "1.0.0", Category: "office", Name: "Office Bot", Description: "Slides and sheets."}, Action: "market_install"},
		},
	}
	sb := &State{Model: mb}
	tb := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		MarketPage(c, sb)
	}, 960, 720)
	tb.SetLocale("zh-CN")
	tb.Frame()

	if !tb.HasText("写作") || !tb.HasText("Office") {
		t.Fatalf("expected dynamically extracted bot categories, got: %q", tb.Texts())
	}
	if tb.HasText(i18n.In("zh-CN", "market_category_automation")) {
		t.Fatalf("unexpected hardcoded absent bot category shown: %q", tb.Texts())
	}
	clickButton(t, tb, "写作")
	if !tb.HasText("Copy Bot") || tb.HasText("Office Bot") {
		t.Fatalf("custom bot category filter failed: %q", tb.Texts())
	}

	// Plugins: custom categories extracted directly from list, absent legacy categories hidden.
	mp := &Model{
		Live:       true,
		MarketKind: 0,
		MarketLoad: preview.Fetch{Loaded: true},
		MarketPlugins: []preview.Package{
			{ID: "writer-kit", Name: "Writer Kit", Description: "Writing tools", Category: "market_category_writing", CategoryLabel: "写作", Source: "market_details_source_official", Installable: true},
			{ID: "growth-kit", Name: "Growth Kit", Description: "Marketing tools", Category: "market_category_marketing", Source: "market_details_source_official", Installable: true},
		},
	}
	sp := &State{Model: mp}
	tp := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		MarketPage(c, sp)
	}, 960, 720)
	tp.SetLocale("en")
	tp.Frame()

	if !tp.HasText("写作") || !tp.HasText("Marketing") {
		t.Fatalf("expected dynamically extracted plugin categories, got: %q", tp.Texts())
	}
	if tp.HasText(i18n.In("en", "market_category_entertainment")) {
		t.Fatalf("unexpected hardcoded absent plugin category shown: %q", tp.Texts())
	}
	clickButton(t, tp, "Marketing")
	if !tp.HasText("Growth Kit") || tp.HasText("Writer Kit") {
		t.Fatalf("custom plugin category filter failed: %q", tp.Texts())
	}
}
