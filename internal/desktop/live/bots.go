package live

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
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

func (r *Runtime) openBot(id string) {
	// Navigate only to a known accessible chat. Creating a directory discussion
	// requires Node admission and is not part of the roster.
	var recent *viewmodel.Conversation
	node := r.controller.Target().String()
	find := func(list []*viewmodel.Conversation) {
		for _, cv := range list {
			if cv.Node != node || cv.Archived || cv.Bot == nil || cv.Bot.ID != id {
				continue
			}
			if recent == nil || cv.Updated.After(recent.Updated) || cv.Updated.Equal(recent.Updated) && cv.Created > recent.Created {
				recent = cv
			}
		}
	}
	data := r.App.Sidebar.Data
	find(data.Unassigned)
	for _, project := range data.Projects {
		find(project.Conversations)
	}
	if recent != nil {
		r.App.OpenConversationOn(recent.Node, recent.ID)
		return
	}
	r.App.Navigate(shell.SettingsPage)
	r.App.Settings.Open(settings.Bots)
	r.App.Settings.EditBot(id)
}
