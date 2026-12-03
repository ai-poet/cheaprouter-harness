package settings

import (
	"slices"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestTeamMemberDraft(t *testing.T) {
	en := func(key string) string { return i18n.In("en", key) }
	m := &Model{
		Roles: []preview.Role{{ID: "lead", Name: "Planner"}, {ID: "member", Name: "Verifier"}},
		Channels: []preview.Channel{{ID: "channel", Name: "Provider", Enabled: true,
			Models: []preview.ChannelModel{{ID: "model", Name: "Fixture"}}}},
	}
	saved := preview.Team{Members: []string{"lead", "member"}, LeadRole: "lead", Features: map[string]string{"speed": "fast"},
		MemberModels: map[string]viewmodel.TeamMemberModel{"lead": {Model: "channel/model", Features: map[string]string{"speed": "fast"}}}}
	e := teamEditor{team: cloneTeamDraft(saved)}
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Column(c).Width(480).Children(func() {
			teamLeadField(c, m, &e.team, false)
			teamMemberRow(c, m, &e, &m.Roles[1])
		})
	}, 800, 650, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	tt.SetLocale("en")
	settle := func() { tt.Frame(); tt.Advance(time.Second); tt.Frame() }
	settle()
	click := func(role ui.Role, name string) {
		t.Helper()
		b, ok := tt.AccessByRole(role, name)
		if !ok {
			t.Fatalf("no %q control: %q", name, tt.Texts())
		}
		tt.ClickAt(b.Bounds.X+b.Bounds.W/2, b.Bounds.Y+b.Bounds.H/2)
		settle()
	}
	label := i18n.In("en", "team_member_model", "name", "Verifier")
	click(ui.RoleButton, label)
	click(ui.RoleOption, "Fixture")
	if got := e.team.MemberModels["member"].Model; got != "channel/model" {
		t.Fatalf("member model draft = %q", got)
	}
	click(ui.RoleButton, label)
	click(ui.RoleOption, en("team_member_model_inherit"))
	if _, overridden := e.team.MemberModels["member"]; overridden {
		t.Fatal("follow Bot did not clear the team override")
	}
	click(ui.RoleMenuButton, en("composer_team_lead"))
	click(ui.RoleMenuItem, "Verifier")
	if e.team.LeadRole != "member" {
		t.Fatalf("lead draft = %q", e.team.LeadRole)
	}
	click(ui.RoleButton, en("team_member_remove"))
	if e.team.LeadRole != "" || slices.Contains(e.team.Members, "member") {
		t.Fatalf("removed member is still configured: %+v", e.team)
	}
	e.team.Features["speed"] = "off"
	e.team.MemberModels["lead"].Features["speed"] = "off"
	removeTeamMember(&e.team, "lead")
	if saved.LeadRole != "lead" || !slices.Equal(saved.Members, []string{"lead", "member"}) ||
		saved.Features["speed"] != "fast" || saved.MemberModels["lead"].Features["speed"] != "fast" || len(e.team.MemberModels) != 0 {
		t.Fatalf("draft aliases saved data or did not clear a removed override: saved=%+v draft=%+v", saved, e.team)
	}
}

func TestTeamTemplatePickerRetainsUncertainChoice(t *testing.T) {
	en := func(key string) string { return i18n.In("en", key) }
	m := &Model{Live: true}
	var calls []string
	var finish func(kit.Outcome)
	m.TeamActions = &TeamActions{InstallTeam: func(key string, done func(kit.Outcome)) {
		calls = append(calls, key)
		finish = done
	}}
	tt := ui.NewTesterWith(func(c *ui.Context) { teams(c, m) }, 850, 700, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	tt.SetLocale("en")
	settle := func() { tt.Frame(); tt.Advance(time.Second); tt.Frame() }
	settle()
	clickButton(t, tt, en("team_from_template"))
	settle()
	research := en("team_template_research_squad")
	clickButton(t, tt, research)
	if !slices.Equal(calls, []string{"research-squad"}) || !m.teamTemplates.pending {
		t.Fatalf("template choice: calls=%v dialog=%+v", calls, m.teamTemplates)
	}
	finish(kit.Uncertain)
	settle()
	if !findButton(t, tt, en("team_template_delivery_squad")).Disabled {
		t.Fatal("another template was enabled while the first outcome was unknown")
	}
	clickButton(t, tt, research)
	if !slices.Equal(calls, []string{"research-squad", "research-squad"}) {
		t.Fatalf("template retry: %v", calls)
	}
	finish(kit.Done)
	settle()
	if m.teamTemplates.open {
		t.Fatal("the successful install did not close the picker")
	}
}

func TestPreviewTeamTemplateReusesBot(t *testing.T) {
	m := &Model{Roles: []preview.Role{{ID: "my-explorer", Key: "explore", Name: "My Explorer"}}}
	template := protocol.TeamTemplates()[0]
	m.previewInstallTeam(template)
	m.previewInstallTeam(template)
	if len(m.Teams) != 1 || len(m.Roles) != 2 || m.Roles[0].Name != "My Explorer" ||
		!slices.Equal(m.Teams[0].Members, []string{"my-explorer", "research"}) || m.Teams[0].LeadRole != "my-explorer" {
		t.Fatalf("template install did not reuse the existing Bot: teams=%+v roles=%+v", m.Teams, m.Roles)
	}
}
