package plugins

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestValidateMarketSources(t *testing.T) {
	valid := protocol.PluginExtension{
		MarketSources: []protocol.PluginMarketSourceDeclaration{
			{
				ID:         "corp",
				Kind:       protocol.MarketKindBots,
				Label:      "Corp Bots",
				CatalogURL: "https://catalog.example.com/bots.json",
				RawURL:     "https://raw.example.com/bots/",
			},
		},
	}
	if err := validateMarketSources(valid); err != nil {
		t.Fatalf("valid market source rejected: %v", err)
	}
	for name, decls := range map[string][]protocol.PluginMarketSourceDeclaration{
		"empty id":   {{ID: "", Kind: protocol.MarketKindBots, Label: "X", CatalogURL: "https://catalog.example.com/bots.json"}},
		"bad kind":   {{ID: "x", Kind: protocol.MarketKind("invalid"), Label: "X", CatalogURL: "https://catalog.example.com/bots.json"}},
		"http url":   {{ID: "x", Kind: protocol.MarketKindBots, Label: "X", CatalogURL: "http://catalog.example.com/bots.json"}},
		"localhost":  {{ID: "x", Kind: protocol.MarketKindBots, Label: "X", CatalogURL: "https://localhost/bots.json"}},
		"sublocal":   {{ID: "x", Kind: protocol.MarketKindBots, Label: "X", CatalogURL: "https://a.localhost/bots.json"}},
		"private ip": {{ID: "x", Kind: protocol.MarketKindBots, Label: "X", CatalogURL: "https://10.0.0.1/bots.json"}},
		"loopback":   {{ID: "x", Kind: protocol.MarketKindBots, Label: "X", CatalogURL: "https://127.0.0.1/bots.json"}},
		"bad rawurl": {{ID: "x", Kind: protocol.MarketKindBots, Label: "X", CatalogURL: "https://catalog.example.com/bots.json", RawURL: "https://192.168.1.5/raw"}},
		"duplicate": {
			{ID: "dup", Kind: protocol.MarketKindPlugins, Label: "A", CatalogURL: "https://a.example.com/c.json"},
			{ID: "dup", Kind: protocol.MarketKindPlugins, Label: "B", CatalogURL: "https://b.example.com/c.json"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateMarketSources(protocol.PluginExtension{MarketSources: decls}); err == nil {
				t.Fatalf("expected %s to fail validation", name)
			}
		})
	}
}
