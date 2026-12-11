package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPluginCategoryAcceptsCustomAndRejectsInvalid(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{"development", "writing", "office", "marketing", "design", "professional", "life", "写作"} {
		raw, err := json.Marshal(valid)
		if err != nil {
			t.Fatalf("marshal %q: %v", valid, err)
		}
		var got PluginCategory
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal valid PluginCategory %q failed: %v", valid, err)
		}
		if string(got) != valid {
			t.Fatalf("got %q, want %q", got, valid)
		}
	}
	for _, invalid := range []string{"", "   ", "bad\ncat", "bad\x00cat", strings.Repeat("a", 65)} {
		raw, _ := json.Marshal(invalid)
		var got PluginCategory
		if err := json.Unmarshal(raw, &got); err == nil {
			t.Fatalf("expected error for invalid PluginCategory %q, got %q", invalid, got)
		}
	}
}

func TestCatalogCategoryLocalizationRoundTrip(t *testing.T) {
	t.Parallel()
	listing := BotCatalogListing{
		Categories: map[string]map[string]string{
			"writing": {"zh-CN": "写作", "en": "Writing"},
		},
		Bots: []BotCatalogEntry{{
			ID:             "copy-writer",
			Version:        "1.0.0",
			Category:       "writing",
			CategoryLabels: map[string]string{"zh-CN": "写作", "en": "Writing"},
			Name:           "Copywriter",
			Description:    "Draft copy",
			Avatar:         "ow-fox-orange",
			Digest:         "sha256:" + strings.Repeat("a", 64),
		}},
	}
	raw, err := json.Marshal(listing)
	if err != nil {
		t.Fatal(err)
	}
	var decoded BotCatalogListing
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal BotCatalogListing with categories failed: %v", err)
	}
	if decoded.Categories["writing"]["zh-CN"] != "写作" || len(decoded.Bots) != 1 ||
		decoded.Bots[0].Category != "writing" || decoded.Bots[0].CategoryLabels["en"] != "Writing" {
		t.Fatalf("unexpected decoded BotCatalogListing: %+v", decoded)
	}

	cat := PluginCategory("marketing")
	entry := DefaultPluginCatalogEntry()
	entry.ID, entry.Name = "campaign-kit", "Campaign Kit"
	entry.Category = &cat
	entry.CategoryLocales = map[string]string{"zh-CN": "营销", "en": "Marketing"}
	pRaw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	var pDecoded PluginCatalogEntry
	if err := json.Unmarshal(pRaw, &pDecoded); err != nil {
		t.Fatalf("unmarshal PluginCatalogEntry with custom category failed: %v", err)
	}
	if pDecoded.Category == nil || *pDecoded.Category != "marketing" || pDecoded.CategoryLocales["zh-CN"] != "营销" {
		t.Fatalf("unexpected decoded PluginCatalogEntry: %+v", pDecoded)
	}
}
