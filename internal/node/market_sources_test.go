package node

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestMarketHTTPPolicyAndProxy(t *testing.T) {
	t.Run("normalizedProxyAddr", func(t *testing.T) {
		cases := []struct {
			raw  string
			want string
		}{
			{"http://127.0.0.1:7890", "127.0.0.1:7890"},
			{"http://127.0.0.1", "127.0.0.1:80"},
			{"https://proxy.example.com", "proxy.example.com:443"},
			{"socks5://127.0.0.1", "127.0.0.1:1080"},
		}
		for _, tc := range cases {
			u, err := url.Parse(tc.raw)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.raw, err)
			}
			if got := normalizedProxyAddr(u); got != tc.want {
				t.Fatalf("normalizedProxyAddr(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("validatePluginMarketHost rejects loopback and private IPs", func(t *testing.T) {
		for _, host := range []string{"127.0.0.1", "localhost", "10.0.0.1", "192.168.1.1", "169.254.169.254"} {
			if _, err := validatePluginMarketHost(t.Context(), host); err == nil {
				t.Fatalf("expected validatePluginMarketHost(%q) to fail", host)
			}
		}
	})

	t.Run("marketCheckRedirect blocks downgrade and cross-origin custom headers", func(t *testing.T) {
		orig, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://market.example.com/catalog.json", nil)
		httpTarget, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://market.example.com/catalog.json", nil)
		if err := marketCheckRedirect(httpTarget, []*http.Request{orig}); err == nil {
			t.Fatal("expected HTTPS->HTTP redirect downgrade to be rejected")
		}
		ctx := context.WithValue(t.Context(), marketReqPolicyKey{}, marketReqPolicy{customHeaders: true})
		otherHost, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://other.example.com/catalog.json", nil)
		if err := marketCheckRedirect(otherHost, []*http.Request{orig}); err == nil {
			t.Fatal("expected cross-origin redirect with custom headers to be rejected")
		}
		// Proxied -> direct (NO_PROXY) redirect must be rejected.
		trDirect := &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return nil, nil }}
		ctxProxied := context.WithValue(t.Context(), marketReqPolicyKey{}, marketReqPolicy{
			proxyAddr: "127.0.0.1:7890",
			transport: trDirect,
		})
		directTarget, _ := http.NewRequestWithContext(ctxProxied, http.MethodGet, "https://127.0.0.1:7890/catalog.json", nil)
		if err := marketCheckRedirect(directTarget, []*http.Request{orig}); err == nil {
			t.Fatal("expected proxied->direct redirect to be rejected")
		}
		// Direct -> proxied redirect must also be rejected.
		proxyURL, _ := url.Parse("http://127.0.0.1:7890")
		trProxied := &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return proxyURL, nil }}
		ctxDirect := context.WithValue(t.Context(), marketReqPolicyKey{}, marketReqPolicy{
			proxyAddr: "",
			transport: trProxied,
		})
		proxiedTarget, _ := http.NewRequestWithContext(ctxDirect, http.MethodGet, "https://example.com/catalog.json", nil)
		if err := marketCheckRedirect(proxiedTarget, []*http.Request{orig}); err == nil {
			t.Fatal("expected direct->proxied redirect to be rejected")
		}
	})
}

func TestMarketSourcesListAndRouting(t *testing.T) {
	t.Setenv(botMarketURL, "")
	customTemplate := marketTestTemplate()
	customBots, err := decodeMarketBots([]byte(marketTestDocument(marketTestItem(t, customTemplate))))
	if err != nil {
		t.Fatal(err)
	}
	node, err := StartWithOptions(t.Context(), filepath.Join(t.TempDir(), "profile"), Options{
		ConfigureMarketSources: func(reg *MarketSourceRegistry) {
			reg.Register(MarketSourceSpec{
				Descriptor: protocol.MarketSourceDescriptor{
					ID:           "enterprise-plugins",
					Kind:         protocol.MarketKindPlugins,
					Label:        "Enterprise Plugins",
					LabelLocales: map[string]string{"zh-CN": "企业插件"},
					Priority:     5,
					Origin:       "enterprise",
				},
				SearchPlugins: func(_ context.Context, query string, page uint32, _ bool) (protocol.PluginCatalogPage, error) {
					entry := protocol.DefaultPluginCatalogEntry()
					entry.ID, entry.Name = "corp-tool", "Corp Tool ("+query+")"
					return protocol.PluginCatalogPage{Page: max(page, 1), Pages: 1, Entries: []protocol.PluginCatalogEntry{entry}}, nil
				},
			})
			reg.Register(MarketSourceSpec{
				Descriptor: protocol.MarketSourceDescriptor{
					ID:       "enterprise-skills",
					Kind:     protocol.MarketKindSkills,
					Label:    "Enterprise Skills",
					Priority: 5,
					Origin:   "enterprise",
				},
				SearchSkills: func(_ context.Context, query string, page uint32, _ bool) (protocol.PluginSkillcatalogPage, error) {
					entry := protocol.DefaultPluginSkillcatalogEntry()
					entry.ID, entry.Name = "corp-skill", "Corp Skill ("+query+")"
					total := uint64(1)
					return protocol.PluginSkillcatalogPage{
						Page: max(page, 1), Total: &total,
						QueryScope: protocol.PluginSkillcatalogQueryScopeCatalog,
						Entries:    []protocol.PluginSkillcatalogEntry{entry},
					}, nil
				},
			})
			reg.Register(MarketSourceSpec{
				Descriptor: protocol.MarketSourceDescriptor{
					ID:       "enterprise-bots",
					Kind:     protocol.MarketKindBots,
					Label:    "Enterprise Bots",
					Priority: 5,
					Origin:   "enterprise",
				},
				CatalogURL: "https://bots.example.com/catalog.json",
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })

	// list_market_sources exposes built-in and configured sources in deterministic order.
	out := commandFixture(t, node, protocol.Command{Kind: "list_market_sources"})
	listed, ok := dispatchPayload[protocol.MarketSources](out.Data)
	if !ok {
		t.Fatalf("list_market_sources output = %+v", out)
	}
	var skillSources []protocol.MarketSourceDescriptor
	hasEnterprisePlugin := false
	for _, s := range listed.Sources {
		if s.Kind == protocol.MarketKindSkills {
			skillSources = append(skillSources, s)
		}
		if s.Kind == protocol.MarketKindPlugins && s.ID == "enterprise-plugins" {
			hasEnterprisePlugin = true
			if got := protocol.LocalizedMarketSourceLabel(s, "zh-CN"); got != "企业插件" {
				t.Fatalf("localized label = %q, want 企业插件", got)
			}
		}
	}
	if !hasEnterprisePlugin {
		t.Fatalf("missing configured enterprise-plugins source: %+v", listed.Sources)
	}
	if got := protocol.DefaultMarketSourceID(skillSources, "zh-CN"); got != MarketSourceSkillhub {
		t.Fatalf("zh-CN default skill source = %q, want %q", got, MarketSourceSkillhub)
	}
	if got := protocol.DefaultMarketSourceID(skillSources, "en-US"); got != MarketSourceSkillsSh {
		t.Fatalf("en-US default skill source = %q, want %q", got, MarketSourceSkillsSh)
	}

	// Custom plugin and skill search routing via source_id.
	pluginPageOut := commandFixture(t, node, protocol.Command{
		Kind: "search_plugin_catalog",
		Data: protocol.CommandSearchPluginCatalogPayload{
			Source: protocol.PluginCatalogSourceOfficial, SourceID: "enterprise-plugins", Query: "audit", Page: 1,
		},
	})
	pluginPage, ok := dispatchPayload[protocol.PluginCatalogPage](pluginPageOut.Data)
	if !ok || len(pluginPage.Entries) != 1 || pluginPage.Entries[0].Name != "Corp Tool (audit)" {
		t.Fatalf("custom plugin catalog = %+v", pluginPageOut)
	}
	skillPageOut := commandFixture(t, node, protocol.Command{
		Kind: "search_skill_catalog",
		Data: protocol.CommandSearchSkillCatalogPayload{
			Source: protocol.PluginSkillcatalogSourceOfficial, SourceID: "enterprise-skills", Query: "review", Page: 1,
		},
	})
	skillPage, ok := dispatchPayload[protocol.PluginSkillcatalogPage](skillPageOut.Data)
	if !ok || len(skillPage.Entries) != 1 || skillPage.Entries[0].Name != "Corp Skill (review)" {
		t.Fatalf("custom skill catalog = %+v", skillPageOut)
	}

	// Unregistered source_id returns not_found across plugin, skill, and bot catalogs.
	for _, cmd := range []protocol.Command{
		{Kind: "search_plugin_catalog", Data: protocol.CommandSearchPluginCatalogPayload{Source: protocol.PluginCatalogSourceOfficial, SourceID: "missing", Page: 1}},
		{Kind: "search_skill_catalog", Data: protocol.CommandSearchSkillCatalogPayload{Source: protocol.PluginSkillcatalogSourceOfficial, SourceID: "missing", Page: 1}},
		{Kind: "read_bot_catalog", Data: protocol.ReadBotCatalog{SourceID: "missing"}},
		{Kind: "install_market_bot", Data: protocol.InstallMarketBot{BotID: customBots[0].entry.ID, SourceID: "missing", Digest: customBots[0].entry.Digest}},
	} {
		reply := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), cmd))
		if reply.Fault == nil || reply.Fault.Code != protocol.ErrorCodeNotFound {
			t.Fatalf("%s missing source_id = %+v, want not_found", cmd.Kind, reply)
		}
	}

	// Official bot catalog via explicit source_id still serves built-in bots.
	officialOut := commandFixture(t, node, protocol.Command{Kind: "read_bot_catalog", Data: protocol.ReadBotCatalog{SourceID: MarketSourceOfficial}})
	officialBots, ok := dispatchPayload[protocol.BotCatalogListing](officialOut.Data)
	if !ok || len(officialBots.Bots) != len(builtinMarketBots) {
		t.Fatalf("official bot catalog = %+v", officialOut)
	}

	// Install from a configured custom bot source's verified snapshot.
	spec, ok := node.resolveMarketSource(t.Context(), protocol.MarketKindBots, "enterprise-bots")
	if !ok {
		t.Fatal("enterprise-bots source not resolved")
	}
	node.customBotMarket(spec).available.Store(&remoteMarketBots{bots: customBots})
	installReply := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "install_market_bot",
		Data: protocol.InstallMarketBot{
			BotID:    customBots[0].entry.ID,
			SourceID: "enterprise-bots",
			Digest:   customBots[0].entry.Digest,
		},
	}))
	if installReply.Fault != nil || installReply.Output.Kind != "role" {
		t.Fatalf("custom source install_market_bot = %+v", installReply)
	}
	installed, _ := dispatchPayload[protocol.RoleProfile](installReply.Output.Data)
	if installed.Catalog == nil || installed.Catalog.ID != customTemplate.ID || installed.Catalog.Digest != customBots[0].entry.Digest {
		t.Fatalf("installed custom market bot = %+v", installed)
	}
	if !slices.ContainsFunc(installed.BotSkills, func(s protocol.RoleSkillSummary) bool {
		return s.ID == "citations" && s.Origin == protocol.RoleSkillOriginPreinstalled
	}) {
		t.Fatalf("expected preinstalled skill from custom market bot, got %+v", installed.BotSkills)
	}
}
