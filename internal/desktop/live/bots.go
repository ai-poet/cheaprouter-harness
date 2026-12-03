package live

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// Untouched legacy delegation defaults remain in Teams > Roles and do not
// populate a fresh personal Bot roster. Match the seeded profile, not its
// key alone: a configured role with the same key belongs in the roster.
func delegationPreset(role protocol.RoleProfile) bool {
	if role.Catalog != nil || !role.ReadOnly || role.Revision > 1 || role.Model != nil || role.Appearance == nil {
		return false
	}
	switch role.Key {
	case "explore":
		return role.Name == "Explore" && role.Description == "Read existing code and report findings with exact paths" &&
			*role.Appearance == (protocol.ProjectsAppearance{Icon: "code", Color: "teal"})
	case "research":
		return role.Name == "Research" && role.Description == "Investigate public sources and return supported conclusions" &&
			*role.Appearance == (protocol.ProjectsAppearance{Icon: "globe", Color: "violet"})
	}
	return false
}

func (r *Runtime) installBot(key string, done func(kit.Outcome)) {
	r.teamCommand("bot-template/"+key,
		protocol.Command{Kind: "install_bot_template", Data: protocol.InstallBotTemplate{Key: key}},
		false, "bot_created", done)
}
