package protocol

import (
	"encoding/json"
	"slices"
	"strings"
)

// MarketKind identifies one of the four Market catalog tabs.
type MarketKind string

const (
	MarketKindPlugins MarketKind = "plugins"
	MarketKindSkills  MarketKind = "skills"
	MarketKindThemes  MarketKind = "themes"
	MarketKindBots    MarketKind = "bots"
)

// Valid reports whether kind is a supported market catalog tab.
func (kind MarketKind) Valid() bool {
	switch kind {
	case MarketKindPlugins, MarketKindSkills, MarketKindThemes, MarketKindBots:
		return true
	default:
		return false
	}
}

// MarketSourceDescriptor describes one configured catalog source for a market tab.
type MarketSourceDescriptor struct {
	ID             string            `json:"id"`
	Kind           MarketKind        `json:"kind"`
	Label          string            `json:"label"`
	LabelLocales   map[string]string `json:"label_locales,omitempty"`
	DefaultLocales []string          `json:"default_locales,omitempty"`
	Priority       int               `json:"priority,omitempty"`
	BuiltIn        bool              `json:"built_in,omitempty"`
	Origin         string            `json:"origin,omitempty"`
}

func (value *MarketSourceDescriptor) UnmarshalJSON(data []byte) error { return Decode(data, value) }
func (value *MarketSourceDescriptor) DecodeJSON(d *Decoder) error {
	type plain MarketSourceDescriptor
	return d.Object((*plain)(value), []string{"id", "kind", "label"}, false)
}
func (value MarketSourceDescriptor) MarshalJSON() ([]byte, error) {
	type plain MarketSourceDescriptor
	encoded := plain(value)
	if len(encoded.LabelLocales) == 0 {
		encoded.LabelLocales = nil
	}
	if len(encoded.DefaultLocales) == 0 {
		encoded.DefaultLocales = nil
	}
	return json.Marshal(encoded)
}

// MarketSources is the list_market_sources command output.
type MarketSources struct {
	Sources []MarketSourceDescriptor `json:"sources"`
}

func (value *MarketSources) UnmarshalJSON(data []byte) error { return Decode(data, value) }
func (value *MarketSources) DecodeJSON(d *Decoder) error {
	type plain MarketSources
	return d.Object((*plain)(value), []string{"sources"}, false)
}
func (value MarketSources) MarshalJSON() ([]byte, error) {
	type plain MarketSources
	encoded := plain(value)
	encoded.Sources = normalizeCollections(encoded.Sources)
	return json.Marshal(encoded)
}

// PluginMarketSourceDeclaration declares an external HTTP catalog source
// contributed by a plugin manifest.
type PluginMarketSourceDeclaration struct {
	ID             string            `json:"id"`
	Kind           MarketKind        `json:"kind"`
	Label          string            `json:"label"`
	LabelLocales   map[string]string `json:"label_locales,omitempty"`
	CatalogURL     string            `json:"catalog_url"`
	RawURL         string            `json:"raw_url,omitempty"`
	DefaultLocales []string          `json:"default_locales,omitempty"`
	Priority       int               `json:"priority,omitempty"`
}

func (value *PluginMarketSourceDeclaration) UnmarshalJSON(data []byte) error {
	return Decode(data, value)
}
func (value *PluginMarketSourceDeclaration) DecodeJSON(d *Decoder) error {
	type plain PluginMarketSourceDeclaration
	return d.Object((*plain)(value), []string{"id", "kind", "label", "catalog_url"}, false)
}

// LocalizedMarketSourceLabel returns the localized display label for desc.
func LocalizedMarketSourceLabel(desc MarketSourceDescriptor, locale string) string {
	loc := strings.TrimSpace(locale)
	if loc != "" && len(desc.LabelLocales) > 0 {
		if label := strings.TrimSpace(desc.LabelLocales[loc]); label != "" {
			return label
		}
		keys := make([]string, 0, len(desc.LabelLocales))
		for k := range desc.LabelLocales {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		lower := strings.ToLower(strings.ReplaceAll(loc, "_", "-"))
		for _, k := range keys {
			if strings.ToLower(strings.ReplaceAll(strings.TrimSpace(k), "_", "-")) == lower {
				if v := strings.TrimSpace(desc.LabelLocales[k]); v != "" {
					return v
				}
			}
		}
		base, _, _ := strings.Cut(lower, "-")
		if base != "" {
			for _, k := range keys {
				if strings.ToLower(strings.ReplaceAll(strings.TrimSpace(k), "_", "-")) == base {
					if v := strings.TrimSpace(desc.LabelLocales[k]); v != "" {
						return v
					}
				}
			}
			for _, k := range keys {
				kb := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(k), "_", "-"))
				if strings.HasPrefix(kb, base+"-") {
					if v := strings.TrimSpace(desc.LabelLocales[k]); v != "" {
						return v
					}
				}
			}
		}
	}
	if strings.TrimSpace(desc.Label) != "" {
		return desc.Label
	}
	return desc.ID
}

// DefaultMarketSourceID picks the default source ID for the given locale.
// Exact locale match wins, followed by language-prefix match (e.g. "zh" for
// "zh-CN"), then wildcard "*", and finally the first available source.
func DefaultMarketSourceID(sources []MarketSourceDescriptor, locale string) string {
	if len(sources) == 0 {
		return ""
	}
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(locale), "_", "-"))
	base, _, _ := strings.Cut(norm, "-")
	wildcard := ""
	prefixMatch := ""
	for _, src := range sources {
		for _, tag := range src.DefaultLocales {
			t := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(tag), "_", "-"))
			if t == "" {
				continue
			}
			if norm != "" && t == norm {
				return src.ID
			}
			if prefixMatch == "" && base != "" && (t == base || strings.HasPrefix(t, base+"-")) {
				prefixMatch = src.ID
			}
			if wildcard == "" && t == "*" {
				wildcard = src.ID
			}
		}
	}
	if prefixMatch != "" {
		return prefixMatch
	}
	if wildcard != "" {
		return wildcard
	}
	return sources[0].ID
}

// BotCatalogListing is the visible directory, without installable prompt bodies.
type BotCatalogListing struct {
	Categories map[string]map[string]string `json:"categories,omitempty"`
	Bots       []BotCatalogEntry            `json:"bots"`
}

func (value BotCatalogListing) MarshalJSON() ([]byte, error) {
	type plain BotCatalogListing
	encoded := plain(value)
	encoded.Categories = normalizeCollections(encoded.Categories)
	encoded.Bots = normalizeCollections(encoded.Bots)
	return json.Marshal(encoded)
}

type BotCatalogEntry struct {
	ID               string             `json:"id"`
	Version          string             `json:"version"`
	Category         string             `json:"category,omitempty"`
	CategoryLabels   map[string]string  `json:"category_labels,omitempty"`
	Name             string             `json:"name"`
	Description      string             `json:"description"`
	Avatar           string             `json:"avatar"`
	Digest           string             `json:"digest"`
	RecommendedModel string             `json:"recommended_model,omitempty"`
	Skills           []RoleSkillSummary `json:"skills,omitempty"`
	Builtin          bool               `json:"builtin,omitempty"`
}

func (value BotCatalogEntry) MarshalJSON() ([]byte, error) {
	type plain BotCatalogEntry
	encoded := plain(value)
	encoded.CategoryLabels = normalizeCollections(encoded.CategoryLabels)
	encoded.Skills = normalizeCollections(encoded.Skills)
	return json.Marshal(encoded)
}

type ReadBotCatalog struct {
	SourceID string `json:"source_id,omitempty"`
	// Revalidate checks an enabled source even if its success TTL has not elapsed.
	Revalidate bool `json:"revalidate,omitempty"`
}

func (v *ReadBotCatalog) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *ReadBotCatalog) DecodeJSON(d *Decoder) error {
	type plain ReadBotCatalog
	return d.Object((*plain)(v), nil, true)
}

type InstallMarketBot struct {
	BotID    string         `json:"bot_id"`
	SourceID string         `json:"source_id,omitempty"`
	Digest   string         `json:"digest"`
	Team     *TeamReference `json:"team,omitempty"`
}

func (v *InstallMarketBot) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *InstallMarketBot) DecodeJSON(d *Decoder) error {
	type plain InstallMarketBot
	return d.Object((*plain)(v), []string{"bot_id", "digest"}, true)
}

func init() {
	commandVariants["read_bot_catalog"] = func() any { return new(ReadBotCatalog) }
	commandVariants["install_market_bot"] = func() any { return new(InstallMarketBot) }
	commandVariants["list_market_sources"] = nil
	outputVariants["bot_catalog"] = func() any { return new(BotCatalogListing) }
	outputVariants["market_sources"] = func() any { return new(MarketSources) }
}
