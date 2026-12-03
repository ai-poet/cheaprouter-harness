package sidebar

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/egoist/mygo/ui"
)

func TestBotAndTeamDirectorySidebarOnlyWithRoster(t *testing.T) {
	data := &viewmodel.Data{Unassigned: []*viewmodel.Conversation{{ID: "chat", Title: "Ordinary chat"}}}
	s := New(data, "chat")
	var opened viewmodel.DirectoryContact
	var fresh bool
	s.Actions = &Actions{OpenDirectory: func(contact viewmodel.DirectoryContact, newChat bool) {
		opened, fresh = contact, newChat
	}}
	tt := ui.NewTester(func(c *ui.Context) { View(c, s) }, 215, 680)
	tt.SetLocale("en")
	label := i18n.In("en", "settings_bots")
	tt.Frame()
	if tt.HasText(label) {
		t.Fatal("an empty Bot section is visible")
	}
	bot := viewmodel.DirectoryContact{Node: "local", Kind: "bot", ID: "research-2", Name: "Research Bot", Avatar: "avatar-fox"}
	team := viewmodel.DirectoryContact{Node: "other", Kind: "team", ID: "research-2", Name: "Research Team"}
	data.Directory = []viewmodel.DirectoryContact{bot, team}
	tt.Frame()
	row, ok := tt.AccessByRole(ui.RoleButton, "Research Bot")
	if !ok || !tt.HasText(label) || !tt.HasText("Ordinary chat") {
		t.Fatalf("Bot section or chat missing: %v", tt.Texts())
	}
	tt.ClickAt(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
	tt.Frame()
	if opened != bot || fresh {
		t.Fatalf("ordinary click opened %+v, fresh %v", opened, fresh)
	}
	if !tt.HasText(i18n.In("en", "settings_teams")) {
		t.Fatal("Team section did not render")
	}
	if err := tt.RightClick(team.Name); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.ChooseMenuItem(i18n.In("en", "directory_new_chat")); err != nil {
		t.Fatal(err)
	}
	if opened != team || !fresh {
		t.Fatalf("New chat opened %+v, fresh %v", opened, fresh)
	}
	data.Directory = nil
	tt.Frame()
	if tt.HasText(label) {
		t.Fatal("Bot section remained after deleting the last Bot")
	}
}
