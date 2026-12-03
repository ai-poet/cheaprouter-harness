package live

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preferences"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestBotRosterAndWelcomeProjection(t *testing.T) {
	explore := protocol.RoleProfile{
		ID: protocol.NewRoleID(), Revision: 1, ReadOnly: true, Key: "explore", Name: "Explore",
		Description: "Read existing code and report findings with exact paths",
		Appearance:  &protocol.ProjectsAppearance{Icon: "code", Color: "teal"},
	}
	installed := protocol.RoleProfile{
		ID: protocol.NewRoleID(), Revision: 1, Key: "explore-2", Name: "My Explore",
		Appearance: &protocol.ProjectsAppearance{Icon: "avatar-fox", Color: "none"},
	}
	associated, ordinary := protocol.NewSessionID(), protocol.NewSessionID()
	snapshot := protocol.Snapshot{Roles: []protocol.RoleProfile{explore}, Sessions: []protocol.Session{
		{ID: associated, Association: &protocol.ConversationAssociation{Bot: &installed.ID}},
		{ID: ordinary},
	}}
	if d := Sidebar(snapshot, preferences.Default()); len(d.Directory) != 0 || d.Find(associated.String()).Bot != nil {
		t.Fatalf("pristine preset or unavailable association populated roster: %+v", d.Directory)
	}
	snapshot.Roles = append(snapshot.Roles, installed)
	d := Sidebar(snapshot, preferences.Default())
	want := conversation.Bot{ID: installed.ID.String(), Name: installed.Name, Avatar: "avatar-fox"}
	if len(d.Directory) != 1 || d.Directory[0].ID != want.ID || d.Directory[0].Name != want.Name ||
		d.Directory[0].Avatar != want.Avatar || d.Directory[0].Kind != protocol.DirectoryBot {
		t.Fatalf("Bot roster = %+v, want %+v", d.Directory, want)
	}
	if bot := d.Find(associated.String()).Bot; bot == nil || *bot != want || d.Find(ordinary.String()).Bot != nil {
		t.Fatalf("wrong hero identity: %+v", bot)
	}
}
