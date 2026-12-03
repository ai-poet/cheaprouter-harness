package protocol

// BotCatalogListing is the visible directory, without installable prompt bodies.
type BotCatalogListing struct {
	Bots []BotCatalogEntry `json:"bots"`
}

type BotCatalogEntry struct {
	ID               string             `json:"id"`
	Version          string             `json:"version"`
	Name             string             `json:"name"`
	Description      string             `json:"description"`
	Avatar           string             `json:"avatar"`
	Digest           string             `json:"digest"`
	RecommendedModel string             `json:"recommended_model,omitempty"`
	Skills           []RoleSkillSummary `json:"skills,omitempty"`
	Builtin          bool               `json:"builtin,omitempty"`
}

type ReadBotCatalog struct {
	// Revalidate checks an enabled source even if its success TTL has not elapsed.
	Revalidate bool `json:"revalidate,omitempty"`
}

func (v *ReadBotCatalog) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *ReadBotCatalog) DecodeJSON(d *Decoder) error {
	type plain ReadBotCatalog
	return d.Object((*plain)(v), nil, true)
}

type InstallMarketBot struct {
	BotID  string         `json:"bot_id"`
	Digest string         `json:"digest"`
	Team   *TeamReference `json:"team,omitempty"`
}

func (v *InstallMarketBot) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *InstallMarketBot) DecodeJSON(d *Decoder) error {
	type plain InstallMarketBot
	return d.Object((*plain)(v), []string{"bot_id", "digest"}, true)
}

func init() {
	commandVariants["read_bot_catalog"] = func() any { return new(ReadBotCatalog) }
	commandVariants["install_market_bot"] = func() any { return new(InstallMarketBot) }
	outputVariants["bot_catalog"] = func() any { return new(BotCatalogListing) }
}
