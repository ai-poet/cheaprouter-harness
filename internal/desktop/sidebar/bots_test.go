package sidebar

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/egoist/mygo/ui"
)

func TestBotSidebarOnlyWithRoster(t *testing.T) {
	data := &viewmodel.Data{Unassigned: []*viewmodel.Conversation{{ID: "chat", Title: "Ordinary chat"}}}
	s := New(data, "chat")
	var opened string
	s.Actions = &Actions{OpenBot: func(id string) { opened = id }}
	tt := ui.NewTester(func(c *ui.Context) { View(c, s) }, 215, 680)
	tt.SetLocale("en")
	label := i18n.In("en", "settings_bots")
	tt.Frame()
	if tt.HasText(label) {
		t.Fatal("an empty Bot section is visible")
	}
	data.Bots = []conversation.Bot{{ID: "research-2", Name: "Research Bot", Avatar: "avatar-fox"}}
	tt.Frame()
	row, ok := tt.AccessByRole(ui.RoleButton, "Research Bot")
	if !ok || !tt.HasText(label) || !tt.HasText("Ordinary chat") {
		t.Fatalf("Bot section or chat missing: %v", tt.Texts())
	}
	tt.ClickAt(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
	tt.Frame()
	if opened != "research-2" {
		t.Fatalf("opened %q", opened)
	}
	data.Bots = nil
	tt.Frame()
	if tt.HasText(label) {
		t.Fatal("Bot section remained after deleting the last Bot")
	}
}
