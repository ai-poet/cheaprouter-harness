package settings

import (
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestBotRosterTemplate(t *testing.T) {
	en := func(key string) string { return i18n.In("en", key) }
	m := &Model{Live: true, Roles: []viewmodel.Role{{ID: "builtin", Name: "Built-in Explore", DelegationPreset: true}}}
	var calls []string
	var finish func(kit.Outcome)
	m.TeamActions = &TeamActions{InstallBot: func(key string, done func(kit.Outcome)) {
		calls = append(calls, key)
		finish = done
	}}
	tt := ui.NewTesterWith(func(c *ui.Context) { bots(c, m) }, 350, 680, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	tt.SetLocale("en")
	settle := func() { tt.Frame(); tt.Advance(time.Second); tt.Frame() }
	settle()
	if !tt.HasText(en("bots_empty")) || tt.HasText("Built-in Explore") {
		t.Fatalf("fresh roster: %v", tt.Texts())
	}
	clickButton(t, tt, en("bot_from_template"))
	settle()
	clickButton(t, tt, en("bot_template_explore"))
	if len(calls) != 1 || calls[0] != "explore" || !m.botTemplates.pending {
		t.Fatalf("template choice: calls=%v dialog=%+v", calls, m.botTemplates)
	}
	finish(kit.Uncertain)
	settle()
	if !findButton(t, tt, en("bot_template_research")).Disabled {
		t.Fatal("an unresolved install permits selecting a different template")
	}
	clickButton(t, tt, en("bot_template_explore"))
	if len(calls) != 2 || calls[1] != "explore" {
		t.Fatalf("receipt retry used another template: %v", calls)
	}
	m.Roles = append(m.Roles, viewmodel.Role{ID: "bot", Key: "explore-2", Name: "Explore", Description: "Read-only code exploration"})
	finish(kit.Done)
	settle()
	if m.botTemplates.open || tt.HasText(en("bots_empty")) || !tt.HasText("Read-only code exploration") {
		t.Fatalf("installed roster: %v", tt.Texts())
	}
}

func TestBotGallerySavesOnlyOnSubmit(t *testing.T) {
	en := func(key string) string { return i18n.In("en", key) }
	m := &Model{Roles: []viewmodel.Role{{ID: "bot", Key: "helper", Name: "Helper", Avatar: "avatar-fox"}}}
	m.EditBot("bot")
	tt := ui.NewTesterWith(func(c *ui.Context) { bots(c, m) }, 350, 780, ui.TesterOptions{Dark: true, Preferences: ui.Preferences{ReduceTransparency: true}})
	tt.SetLocale("en")
	settle := func() { tt.Frame(); tt.Advance(time.Second); tt.Frame() }
	settle()
	clickButton(t, tt, en("role_avatar"))
	settle()
	presets := protocol.BotAvatarChoices()
	key := presets[0]
	if key == protocol.BotAvatarFor("fox") {
		key = presets[1]
	}
	clickButton(t, tt, i18n.In("en", "role_avatar_seed", "seed", key))
	settle()
	if m.roleEdit.role.Avatar != key || m.Roles[0].Avatar != "avatar-fox" {
		t.Fatalf("choice did not remain a draft: %+v", m.roleEdit.role)
	}
	clickButton(t, tt, en("role_save"))
	settle()
	if m.Roles[0].Avatar != key || m.roleEdit.open {
		t.Fatalf("save did not apply the gallery ID: %+v", m.Roles[0])
	}
}
