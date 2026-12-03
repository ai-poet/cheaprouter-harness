package node

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestSuggestionStarterTemplateProvenance(t *testing.T) {
	node := nodeFixture(t)
	run := func(kind string, data any) any {
		t.Helper()
		return commandFixture(t, node, protocol.Command{Kind: kind, Data: data}).Data
	}
	custom := protocol.DefaultRoleProfile()
	custom.ID, custom.Key, custom.Name, custom.TemplateKey = protocol.NewRoleID(), "implement", "Custom implementer", "assistant"
	saved := run("put_role", protocol.CommandPutRolePayload{Role: custom}).(protocol.RoleProfile)
	if saved.TemplateKey != "" {
		t.Fatalf("put_role accepted forged provenance: %q", saved.TemplateKey)
	}
	bot := run("install_bot_template", protocol.InstallBotTemplate{Key: "explore"}).(protocol.RoleProfile)
	if bot.Key == "explore" || bot.TemplateKey != "explore" {
		t.Fatalf("Bot did not retain its template after key collision: %+v", bot)
	}
	bot.Name, bot.TemplateKey = "Renamed Bot", ""
	bot = run("put_role", protocol.CommandPutRolePayload{Role: bot, ExpectedRevision: bot.Revision}).(protocol.RoleProfile)
	if bot.TemplateKey != "explore" {
		t.Fatalf("ordinary Bot save removed provenance: %+v", bot)
	}
	team := run("install_team_template", protocol.InstallTeamTemplate{Key: "delivery-squad"}).(protocol.TeamProfile)
	if team.TemplateKey != "delivery-squad" || len(team.Members) == 0 || team.Members[0] != saved.ID {
		t.Fatalf("template install did not retain origin and reuse the existing member: %+v", team)
	}
	team.TemplateKey = "research-squad"
	team = run("put_team", protocol.CommandPutTeamPayload{Team: team, ExpectedRevision: team.Revision}).(protocol.TeamProfile)
	if team.TemplateKey != "delivery-squad" {
		t.Fatalf("ordinary Team save edited provenance: %+v", team)
	}
	for _, role := range run("list_roles", nil).([]protocol.RoleProfile) {
		if role.ID == saved.ID && role.TemplateKey != "" {
			t.Fatalf("Team install marked a reused member as templated: %+v", role)
		}
	}
}
