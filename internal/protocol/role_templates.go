package protocol

// RoleTemplates returns fresh drafts. Installing one assigns a personal role
// ID and revision; the template key is not a Bot identity.
func RoleTemplates() []RoleProfile {
	return []RoleProfile{ExploreRoleTemplate(), ResearchRoleTemplate()}
}

// BotTemplates returns every built-in Bot template in picker order.
func BotTemplates() []RoleProfile {
	templates := append([]RoleProfile{DefaultBotTemplate()}, RoleTemplates()...)
	for i := range templates {
		templates[i].Appearance = &ProjectsAppearance{Icon: BotAvatarFor(templates[i].Key), Color: "none"}
	}
	return templates
}

func DefaultBotTemplate() RoleProfile {
	return RoleProfile{
		Key: "assistant", Name: "Assistant",
		Skills:       []string{},
		Description:  "General-purpose assistant that helps plan, answer questions, and execute everyday tasks",
		Instructions: "Help the user clearly and directly within the session's permissions. Keep answers concise, verify facts before claiming completion, and ask when a key preference is unspecified.",
	}
}

func ExploreRoleTemplate() RoleProfile {
	limit := uint32(8)
	return RoleProfile{
		Key: "explore", Name: "Explore", ReadOnly: true, MaxTurns: &limit,
		Skills:       []string{},
		Description:  "Inspect a bounded codebase area quickly and return concise file:line findings",
		Instructions: "Answer only the assigned codebase question in the fewest read-only turns possible (usually 1-3 parallel batches). Search and read directly, stop as soon as the target files and facts are confirmed without expanding into unrelated areas, and return concise confirmed findings with exact file:line pointers.",
	}
}

func ResearchRoleTemplate() RoleProfile {
	limit := uint32(8)
	return RoleProfile{
		Key: "research", Name: "Research", ReadOnly: true, MaxTurns: &limit,
		Skills:       []string{},
		Description:  "Investigate public sources and return cited conclusions",
		Instructions: "Investigate the assigned question using available read-only tools. Lead with evidence-backed conclusions, inline source links, dates where relevant, and conflicting or missing evidence. State when source access is unavailable or the evidence is insufficient.",
	}
}

type InstallBotTemplate struct {
	Key string `json:"key,omitempty"`
}

func (v *InstallBotTemplate) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *InstallBotTemplate) DecodeJSON(d *Decoder) error {
	type plain InstallBotTemplate
	return d.Object((*plain)(v), []string{"key"}, true)
}

type InstallTeamTemplate struct {
	Key string `json:"key,omitempty"`
}

func (v *InstallTeamTemplate) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *InstallTeamTemplate) DecodeJSON(d *Decoder) error {
	type plain InstallTeamTemplate
	return d.Object((*plain)(v), []string{"key"}, true)
}

func init() {
	commandVariants["install_bot_template"] = func() any { return new(InstallBotTemplate) }
	commandVariants["install_team_template"] = func() any { return new(InstallTeamTemplate) }
}
