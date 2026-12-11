package live

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preferences"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestTeamsProjection(t *testing.T) {
	t.Run("editor retains the original revision and non-form fields", func(t *testing.T) {
		role := protocol.DefaultRoleProfile()
		role.ID, role.Revision, role.Key, role.Name = protocol.RoleID{1}, 3, "review", "Review"
		budget := uint32(9)
		features := map[string]string{"speed": "fast"}
		role.Model = &protocol.RoleModel{Provider: protocol.ProviderID{2}, Model: "vendor/model", Features: &features}
		role.MaxTurns = &budget
		role.Skills = []string{"fixture:review"}
		role.Appearance = &protocol.ProjectsAppearance{Icon: "code", Color: "blue"}
		tools := []protocol.PluginConversationTool{}
		role.Tools = &tools
		r := &Runtime{teams: &teamState{roles: map[string]protocol.RoleProfile{profileKey(role.ID.String(), 3): role}, teams: map[string]protocol.TeamProfile{}}}
		draft := roleView(role)
		draft.Name = "Code review"
		updated := role
		updated.Revision = 4
		updated.MaxTurns = new(uint32(12))
		r.teams.roles[profileKey(role.ID.String(), 4)] = updated
		got, err := r.roleDraft(draft)
		if err != nil || got.Revision != 3 || got.Name != "Code review" || !reflect.DeepEqual(got.MaxTurns, role.MaxTurns) || !reflect.DeepEqual(got.Skills, role.Skills) || !reflect.DeepEqual(got.Tools, role.Tools) || !reflect.DeepEqual(got.Appearance, role.Appearance) || !reflect.DeepEqual(got.Model.Features, role.Model.Features) {
			t.Fatalf("editor changed immutable base fields: %#v, %v", got, err)
		}
		// The editor's feature options are the model's: nil follows, an
		// empty map turns the model's features off.
		if !reflect.DeepEqual(draft.Features, features) {
			t.Fatalf("the editor shows features %v", draft.Features)
		}
		draft.Features = nil
		if got, err = r.roleDraft(draft); err != nil || got.Model.Features != nil {
			t.Fatalf("a role that follows keeps features %v, %v", got.Model.Features, err)
		}
		draft.Features = map[string]string{}
		if got, err = r.roleDraft(draft); err != nil || got.Model.Features == nil || len(*got.Model.Features) != 0 {
			t.Fatalf("a role with its features off saves %v, %v", got.Model.Features, err)
		}
		if follows := roleView(protocol.RoleProfile{Model: &protocol.RoleModel{}}); follows.Features != nil {
			t.Fatalf("a model without features shows %v", follows.Features)
		}
		team := protocol.DefaultTeamProfile()
		team.ID, team.Revision, team.Key, team.Name = protocol.TeamID{1}, 7, "stable-key", "Team"
		team.Appearance = role.Appearance
		team.Model = role.Model
		team.Members = []protocol.RoleID{role.ID}
		team.Lead = &role.ID
		memberModel := *role.Model
		memberModel.Features = new(map[string]string{})
		team.MemberModels = map[protocol.RoleID]protocol.RoleModel{role.ID: memberModel}
		r.teams.teams[profileKey(team.ID.String(), team.Revision)] = team
		td := teamView(team)
		if td.LeadRole != role.ID.String() || td.Lead == td.LeadRole || td.MemberModels[role.ID.String()].Features == nil {
			t.Fatalf("wrong lead or member model projection: %+v", td)
		}
		td.Name = "Renamed team"
		tg, err := r.teamDraft(td)
		if err != nil || tg.Key != team.Key || tg.Revision != 7 || !reflect.DeepEqual(tg.Appearance, team.Appearance) || !reflect.DeepEqual(tg.Model.Features, team.Model.Features) {
			t.Fatal("team rename discarded captured fields", tg, err)
		}
		if !reflect.DeepEqual(tg.Lead, team.Lead) || !reflect.DeepEqual(tg.MemberModels, team.MemberModels) {
			t.Fatalf("the editor did not round-trip the lead and member overrides: %+v", tg)
		}
		td.LeadRole, td.Members, td.MemberModels = "", nil, nil
		if tg, err = r.teamDraft(td); err != nil || tg.Lead != nil || len(tg.Members) != 0 || len(tg.MemberModels) != 0 {
			t.Fatalf("removed member settings returned on save: %+v, %v", tg, err)
		}
		if got := teamKey("123 Team", []protocol.TeamProfile{{Key: "team-123-team"}}); got != "team-123-team-2" {
			t.Fatal(got)
		}
		if got := teamKey("中文", nil); got != "team" {
			t.Fatal(got)
		}
	})
	t.Run("an older settings read does not lower the revision held", func(t *testing.T) {
		r := &Runtime{App: shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}}), teams: &teamState{}}
		field := &r.App.Settings.Concurrency
		r.acceptTeamRead(protocol.TeamSettings{Revision: 5, ChildConcurrency: 4})
		inherited := &protocol.ConfigurationOrigin{}
		r.acceptTeamRead(protocol.TeamSettings{Revision: 4, ChildConcurrency: 2, Source: inherited})
		if field.Revision != 5 || field.Saved != 4 || field.Draft != 4 || r.teams.observed != 5 || r.App.Settings.ConcurrencyReadOnly {
			t.Fatalf("an older read left %+v, observed %d", *field, r.teams.observed)
		}
		field.Pending = true
		r.acceptTeamRead(protocol.TeamSettings{Revision: 6, ChildConcurrency: 3, Source: inherited})
		if r.App.Settings.ConcurrencyReadOnly {
			t.Fatal("an ignored read made the pending field read-only")
		}
		field.Pending = false
		if r.acceptTeamRead(protocol.TeamSettings{Revision: 6, ChildConcurrency: 3, Source: inherited}); field.Revision != 6 || field.Saved != 3 || !r.App.Settings.ConcurrencyReadOnly {
			t.Fatalf("a newer read left %+v", *field)
		}
	})

	t.Run("default roster and explicit member overrides", func(t *testing.T) {
		provider, role := protocol.ProviderID{1}, protocol.RoleID{2}
		model := provider.String() + "/model"
		models := []composer.Model{{ID: model, Reasoning: true, Efforts: []string{"low", "high"}, DefaultEffort: "low"}}
		comp := composer.New(model)
		comp.Team = defaultTeamID
		comp.Effort = 0
		profile := protocol.RoleProfile{ID: role, Name: "Review"}
		roles := protocol.DefaultRoleSnapshot()
		roles.Profiles = []protocol.RoleProfile{profile}
		comp.MemberModels = map[string]*composer.MemberModel{role.String(): memberChoice(comp, profile, roles, models)}
		selected, err := selectedMemberModels(comp, models, roles)
		if err != nil || len(selected) != 0 {
			t.Fatal("inherited controls became an override", selected, err)
		}
		comp.MemberModels[role.String()].Effort = 1
		comp.MemberModels[role.String()].Overridden = true
		selected, err = selectedMemberModels(comp, models, roles)
		if err != nil || len(selected) != 1 || selected[role].Effort == nil || selected[role].Effort.Kind != "high" || selected[role].Features != nil || comp.Model != model || comp.Effort != 0 {
			t.Fatal("member controls changed the lead", selected, err)
		}
		comp.MemberModels[(protocol.RoleID{3}).String()] = &composer.MemberModel{Model: "removed-model", Overridden: true}
		selected, err = selectedMemberModels(comp, models, roles)
		if err != nil || len(selected) != 1 {
			t.Fatal("an absent member blocked the captured roster", selected, err)
		}
		catalog := teamCatalog(protocol.Snapshot{Roles: []protocol.RoleProfile{profile}}, protocol.RoleSnapshot{})
		if len(catalog) != 1 || catalog[0].ID != defaultTeamID || len(catalog[0].Members) != 1 {
			t.Fatal(catalog)
		}
		comp.Team = ""
		selected, err = selectedMemberModels(comp, models, roles)
		if err != nil || len(selected) != 0 {
			t.Fatal("model-only execution retained member overrides")
		}
	})
	t.Run("member edits preserve optional inheritance", func(t *testing.T) {
		provider, role := protocol.ProviderID{1}, protocol.RoleID{2}
		model := provider.String() + "/model"
		models := []composer.Model{{ID: model, Reasoning: true, Efforts: []string{"low", "high"}, DefaultEffort: "low", Features: []composer.Feature{{ID: "speed", Options: []composer.FeatureOption{{ID: "fast"}}}}}}
		original := protocol.RoleModel{Provider: provider, Model: "model"}
		for _, row := range []struct {
			name      string
			override  bool
			edit      string
			wantModel protocol.RoleModel
		}{
			{name: "untouched override", override: true, wantModel: original},
			{name: "override effort", override: true, edit: "effort", wantModel: protocol.RoleModel{Provider: provider, Model: "model", Effort: &protocol.Effort{Kind: "high"}}},
			{name: "role effort", edit: "effort", wantModel: protocol.RoleModel{Provider: provider, Model: "model", Effort: &protocol.Effort{Kind: "high"}}},
			{name: "override features", override: true, edit: "features", wantModel: protocol.RoleModel{Provider: provider, Model: "model", Features: new(map[string]string{})}},
		} {
			t.Run(row.name, func(t *testing.T) {
				comp := composer.New(model)
				comp.Team = defaultTeamID
				comp.Features = map[string]string{"speed": "fast", "unsupported": "choice"}
				roles := protocol.DefaultRoleSnapshot()
				profile := protocol.RoleProfile{ID: role, Model: &original}
				roles.Profiles = []protocol.RoleProfile{profile}
				if row.override {
					roles.Models[role] = original
				}
				choice := memberChoice(comp, profile, roles, models)
				if !reflect.DeepEqual(choice.Features, map[string]string{"speed": "fast"}) {
					t.Fatal("member inherited unsupported features", choice.Features)
				}
				choice.Overridden = true
				switch row.edit {
				case "effort":
					choice.Effort = 1
				case "features":
					choice.Features = map[string]string{}
					choice.InheritFeatures = false
				}
				comp.MemberModels = map[string]*composer.MemberModel{role.String(): choice}
				selected, err := selectedMemberModels(comp, models, roles)
				if err != nil || len(selected) != 1 || !reflect.DeepEqual(selected[role], row.wantModel) {
					t.Fatal("member edit changed untouched optional fields", selected, err)
				}
			})
		}
	})
	t.Run("explicit team selection compares captured revisions", func(t *testing.T) {
		role := protocol.RoleProfile{ID: protocol.RoleID{1}, Revision: 2, Name: "Review"}
		team := protocol.TeamProfile{ID: protocol.TeamID{1}, Revision: 3, Members: []protocol.RoleID{role.ID}}
		for _, row := range []struct {
			name        string
			selected    string
			captured    protocol.RoleSnapshot
			wantChanged bool
			wantMembers int
		}{
			{name: "unchanged stored team", selected: team.ID.String(), captured: protocol.RoleSnapshot{Execution: protocol.ConversationExecutionTeam, Team: &protocol.TeamReference{ID: team.ID, Revision: team.Revision}, Profiles: []protocol.RoleProfile{role}}, wantMembers: 1},
			{name: "new stored team revision", selected: team.ID.String(), captured: protocol.RoleSnapshot{Execution: protocol.ConversationExecutionTeam, Team: &protocol.TeamReference{ID: team.ID, Revision: 2}, Profiles: []protocol.RoleProfile{role}}, wantChanged: true, wantMembers: 1},
			{name: "new role revision", selected: team.ID.String(), captured: protocol.RoleSnapshot{Execution: protocol.ConversationExecutionTeam, Team: &protocol.TeamReference{ID: team.ID, Revision: team.Revision}, Profiles: []protocol.RoleProfile{{ID: role.ID, Revision: 1}}}, wantChanged: true, wantMembers: 1},
			{name: "frozen empty default team", selected: defaultTeamID, captured: protocol.DefaultRoleSnapshot(), wantChanged: true},
			{name: "frozen empty stored team", selected: team.ID.String(), captured: protocol.RoleSnapshot{Execution: protocol.ConversationExecutionTeam, Team: &protocol.TeamReference{ID: team.ID, Revision: team.Revision}}, wantChanged: true},
			{name: "unchanged default team", selected: defaultTeamID, captured: protocol.RoleSnapshot{Execution: protocol.ConversationExecutionTeam, Profiles: []protocol.RoleProfile{role}}, wantMembers: 1},
		} {
			t.Run(row.name, func(t *testing.T) {
				snapshot := protocol.Snapshot{Roles: []protocol.RoleProfile{role}, Teams: []protocol.TeamProfile{team}}
				if changed := teamCatalogChanged(row.selected, snapshot, row.captured); changed != row.wantChanged {
					t.Fatal("incorrect explicit recapture decision", changed)
				}
				for _, shown := range teamCatalog(snapshot, row.captured) {
					if shown.ID == row.selected && len(shown.Members) != row.wantMembers {
						t.Fatal("selected menu replaced the frozen roster", shown.Members)
					}
				}
			})
		}
	})
	t.Run("skills use enabled exact package versions", func(t *testing.T) {
		reference := protocol.PluginReference{Name: "fixture", Digest: "captured", SettingsRevision: 7}
		snapshot := protocol.Snapshot{Plugins: []protocol.PluginSummary{{Name: "fixture", Digest: "current", SettingsRevision: 9, Enabled: true}, {Name: "ordinary", Digest: "ordinary-current", Enabled: true}, {Name: "disabled", Enabled: false}}}
		packages := skillPackages(snapshot)
		current := protocol.PluginReference{Name: "fixture", Digest: "current", SettingsRevision: 9}
		if len(packages) != 2 || packages[0] != current || packages[1].Name != "ordinary" {
			t.Fatal("skill picker omitted ordinary current packages or kept a session's old version", packages)
		}
		name := "Review"
		info := protocol.PluginInfo{Summary: protocol.PluginSummary{Name: reference.Name, Digest: reference.Digest, SettingsRevision: reference.SettingsRevision}, Skills: []protocol.PluginSkill{{Name: "review", DisplayName: &name, DisplayLocales: map[string]string{"zh-CN": "审阅"}}}}
		rows := skillRows(reference, info, "zh-CN")
		if len(rows) != 1 || rows[0].ID != "fixture:review" || rows[0].Label != "审阅" {
			t.Fatal(rows)
		}
		info.Summary.Digest = "other"
		if rows := skillRows(reference, info, "en"); len(rows) != 0 {
			t.Fatal("different package digest contributed skills")
		}
	})
	t.Run("skill failures retry only after picker reopen", func(t *testing.T) {
		failed := protocol.PluginReference{Name: "failed", Digest: "captured", SettingsRevision: 1}
		inflight := protocol.PluginReference{Name: "inflight", Digest: "captured", SettingsRevision: 1}
		other := protocol.PluginReference{Name: "other", Digest: "captured", SettingsRevision: 1}
		state := &teamState{skillReads: map[protocol.PluginReference]bool{failed: true, inflight: true, other: true}, skillFailures: map[protocol.PluginReference]bool{failed: true, other: true}}
		comp := composer.New("fixture")
		opened := 0
		comp.SetReferencePickerOpen(func() {
			opened++
			state.retrySkillReads([]protocol.PluginReference{failed, inflight})
		})
		context := &composer.Context{Models: []composer.Model{{ID: "fixture", Name: "Fixture"}}}
		actions := &pickerViewActions{}
		tester := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			ui.Column(c).Fill().Children(func() { composer.View(c, comp, context, actions) })
		}, 800, 500)
		tester.SetLocale("en")
		tester.Frame()
		tester.Frame()
		if opened != 0 || !state.skillReads[failed] {
			t.Fatal("ordinary frame retried failed skill metadata")
		}
		if err := tester.Click(i18n.In("en", "composer")); err != nil {
			t.Fatal(err)
		}
		tester.Type("@")
		tester.Frame()
		if opened != 1 || state.skillReads[failed] || !state.skillReads[inflight] || !state.skillReads[other] || !state.skillFailures[other] {
			t.Fatal("picker open changed unrelated or in-flight requests", opened, state)
		}
		state.skillReads[failed], state.skillFailures[failed] = true, true
		tester.Frame()
		tester.Frame()
		if opened != 1 || !state.skillReads[failed] {
			t.Fatal("visible picker retried a failed request automatically")
		}
		tester.Key(0, ui.KeyEscape)
		tester.Frame()
		tester.Type(" @")
		tester.Frame()
		if opened != 2 || state.skillReads[failed] || !state.skillReads[inflight] {
			t.Fatal("explicit picker reopen did not retry only the failed request", opened, state)
		}
	})
	t.Run("child titles use their exact canonical origin", func(t *testing.T) {
		name, title, blank := "Review", "Inspect files", "  "
		role := protocol.RoleID{1}
		turn := protocol.TurnID{1}
		for _, row := range []struct {
			name       string
			role       *protocol.RoleID
			roleName   *string
			title      *string
			originTurn protocol.TurnID
			want       string
		}{
			{name: "task title", title: &title, originTurn: turn, want: title},
			{name: "role and task title", role: &role, roleName: &name, title: &title, originTurn: turn, want: name + " " + title},
			{name: "task title without role ownership", roleName: &name, title: &title, originTurn: turn, want: title},
			{name: "role only", role: &role, roleName: &name, originTurn: turn, want: name},
			{name: "localized fallback", originTurn: turn, want: i18n.In("zh-CN", "chat_child")},
			{name: "blank metadata", roleName: &blank, title: &blank, originTurn: turn, want: i18n.In("zh-CN", "chat_child")},
			{name: "another turn", title: &title, originTurn: protocol.TurnID{2}, want: i18n.In("zh-CN", "chat_child")},
		} {
			t.Run(row.name, func(t *testing.T) {
				call := protocol.DefaultConversationPartToolCallPayload()
				call.Name = "spawn_agent"
				call.Summary = &protocol.ToolDetailSummary{Title: row.title}
				page := protocol.ConversationPage{Entries: []protocol.ConversationEntry{{ID: "spawn", Turn: turn, Parts: []protocol.ConversationPart{{Kind: "text", Data: "Earlier part"}, {Kind: "tool_call", Data: call}}}}}
				child := protocol.ConversationChild{Run: protocol.ConversationRun{Session: protocol.SessionID{9}}, Origin: protocol.Delegation{Turn: row.originTurn, Entry: "spawn", Index: 1, Role: row.role}, Name: row.roleName}
				if got := childTitle(&page, child, "zh-CN"); got != row.want {
					t.Fatalf("child title=%q, want %q", got, row.want)
				}
			})
		}
	})
	t.Run("the parent decides every pending child approval", func(t *testing.T) {
		child := protocol.SessionID{2}
		pending := protocol.ConversationApproval{ID: protocol.NewApprovalID(), Session: child, State: protocol.ConversationApprovalStatePending}
		trust := pending
		trust.Ssh = &protocol.SshTrust{Host: "build.example", Port: 22, Key: protocol.SshHostKey{Algorithm: "ssh-ed25519", Fingerprint: "SHA256:fixture"}}
		denied, foreign := pending, pending
		denied.State, foreign.Session = protocol.ConversationApprovalStateDenied, protocol.SessionID{3}
		for name, row := range map[string]struct {
			approval protocol.ConversationApproval
			want     bool
		}{"ordinary": {pending, true}, "host key trust": {trust, true}, "decided": {denied, false}, "another session": {foreign, false}} {
			if childApproval(row.approval, child) != row.want {
				t.Errorf("%s approval: shown in the parent = %v", name, !row.want)
			}
		}
		// The card of a child's host key names the key and the child.
		if view := projectApproval(trust, nil, "en"); view.Trust == nil || view.Trust.Host != "build.example" || view.Remember {
			t.Errorf("host key card lost its key: %+v", view)
		}
	})
	t.Run("capsule watches only children waiting on approval", func(t *testing.T) {
		type row struct {
			status  protocol.ConversationStatus
			waiting *protocol.ActivityWaiting
		}
		var rows []row
		for _, status := range []protocol.ConversationStatus{protocol.ConversationStatusQueued, protocol.ConversationStatusRunning, protocol.ConversationStatusStopping} {
			rows = append(rows, row{status, nil}, row{status, new(protocol.ActivityWaitingInput)}, row{status, new(protocol.ActivityWaitingApproval)})
		}
		for _, row := range rows {
			status, name := row.status, "working"
			if row.waiting != nil {
				name = string(*row.waiting)
			}
			t.Run(string(status)+"/"+name, func(t *testing.T) {
				node, parent, childID, worktree := protocol.NodeID{1}, protocol.SessionID{1}, protocol.SessionID{2}, protocol.WorktreeID{1}
				parentTurn := protocol.TurnID{1}
				origin := &protocol.Delegation{Session: parent, Turn: parentTurn, Entry: "spawn"}
				config := protocol.DefaultSessionConfig()
				config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionAsk
				config.Model = "fixture"
				snapshot := protocol.DefaultSnapshot()
				snapshot.Node = node
				snapshot.Worktrees = []protocol.Worktree{{ID: worktree, Main: true}}
				snapshot.Sessions = []protocol.Session{{ID: parent, Revision: 1, Worktree: worktree, Config: config, Roles: protocol.DefaultRoleSnapshot()}, {ID: childID, Revision: 1, Worktree: worktree, Config: config, Roles: protocol.DefaultRoleSnapshot(), Delegation: &origin}}
				snapshot.Sessions[1].Activity.Waiting = row.waiting
				history := protocol.DefaultConversationSnapshot()
				history.Node, history.Page.Session, history.Page.Revision = node, parent, 1
				history.Page.Runs = []protocol.ConversationRun{{Session: parent, Worktree: worktree, Turn: parentTurn, Sequence: 1, Revision: 1, Kind: protocol.ConversationRunKindTask, Status: protocol.ConversationStatusRunning}}
				call := protocol.DefaultConversationPartToolCallPayload()
				call.Name, call.Summary = "spawn_agent", &protocol.ToolDetailSummary{}
				history.Page.Entries = []protocol.ConversationEntry{{ID: "spawn", Sequence: 1, Turn: parentTurn, Author: "assistant", Parts: []protocol.ConversationPart{{Kind: "tool_call", Data: call}}}}
				history.Page.Children = []protocol.ConversationChild{{Run: protocol.ConversationRun{Session: childID, Worktree: worktree, Turn: protocol.TurnID{2}, Sequence: 2, Revision: 1, Kind: protocol.ConversationRunKindTask, Status: status}, Origin: *origin}}
				transport := &conversationTestTransport{snapshot: snapshot, conversation: history}
				transport.handle = func(request protocol.Request) (link.Response, bool) {
					return link.Response{Output: protocol.Output{Kind: "accepted"}}, request.Command.Kind == "stop_turn"
				}
				controller := client.New(transport)
				if err := controller.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				defer controller.Close()
				changed := make(chan struct{}, 1)
				release, err := controller.WatchConversation(t.Context(), parent, func() {
					select {
					case changed <- struct{}{}:
					default:
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				for {
					state, ready := controller.Conversation(parent)
					if ready && state.Err != nil {
						t.Fatal(state.Err)
					}
					if ready && state.Connected {
						break
					}
					select {
					case <-changed:
					case <-t.Context().Done():
						t.Fatal(t.Context().Err())
					}
				}
				runtime := &Runtime{controller: controller, ctx: t.Context(), busy: map[string]bool{}, conversationSeen: map[protocol.SessionID]bool{}, conversationWatches: map[protocol.SessionID]func(){childID: func() {}}}
				context := &composer.Context{}
				comp := composer.New("")
				runtime.projectChildComposer(&viewmodel.Conversation{ID: parent.String()}, comp, context, "en")
				want := 0
				if status == protocol.ConversationStatusRunning {
					want = 1
				}
				watched := row.waiting != nil && *row.waiting == protocol.ActivityWaitingApproval
				if len(context.Activity.Children) != want || runtime.conversationSeen[childID] != watched {
					t.Fatal("capsule rows or child observation changed", context.Activity.Children, runtime.conversationSeen)
				}
				// Stop reaches the child's own turn once; a stopping child is left alone.
				stops := func() (turns []protocol.TurnID) {
					transport.mu.Lock()
					defer transport.mu.Unlock()
					for _, request := range transport.requests {
						if request.Command.Kind == "stop_turn" {
							turns = append(turns, request.Command.Data.(protocol.CommandStopTurnPayload).Turn)
						}
					}
					return turns
				}
				callbacks := comp.ActivityCallbacks
				if callbacks.StopChild == nil || callbacks.ChildBusy == nil || callbacks.ChildBusy(childID.String()) {
					t.Fatal("child stop was not bound idle")
				}
				callbacks.StopChild(childID.String())
				callbacks.StopChild(childID.String())
				sent := status != protocol.ConversationStatusStopping
				if callbacks.ChildBusy(childID.String()) != sent {
					t.Fatal("child stop busy state did not follow the request")
				}
				runtime.workers.Wait()
				runtime.mu.Lock()
				queue := runtime.queue
				runtime.queue = nil
				runtime.mu.Unlock()
				for _, work := range queue {
					work(nil)
				}
				if turns := stops(); sent && (len(turns) != 1 || turns[0] != (protocol.TurnID{2})) || !sent && len(turns) != 0 {
					t.Fatalf("stop_turn requests = %v", turns)
				}
				if callbacks.ChildBusy(childID.String()) || stops() != nil && len(runtime.childStops) != 0 {
					t.Fatal("child stop stayed busy after its outcome")
				}
			})
		}
	})
	t.Run("child readonly disables the actual running controls", func(t *testing.T) {
		comp := composer.New("fixture")
		comp.Running = true
		comp.Draft = "Keep this draft"
		context := &composer.Context{Readonly: true, Models: []composer.Model{{ID: "fixture", Name: "Fixture"}}}
		actions := &pickerViewActions{}
		tester := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			ui.Column(c).Fill().Children(func() { composer.View(c, comp, context, actions) })
		}, 800, 500)
		tester.SetLocale("en")
		tester.Frame()
		tester.Frame()
		button, ok := tester.AccessByRole(ui.RoleButton, i18n.In("en", "chat_stop"))
		if !ok || !button.Disabled || comp.Draft != "Keep this draft" {
			t.Fatal("readonly child exposed a mutable Stop control", button, ok)
		}
		origin := &protocol.Delegation{Session: protocol.SessionID{1}}
		session := protocol.Session{ID: protocol.SessionID{2}, Delegation: &origin, Config: protocol.SessionConfig{Model: "captured-child", Effort: protocol.Effort{Kind: "high"}}}
		if !delegated(session) {
			t.Fatal("real child was editable")
		}
		child := protocol.ConversationChild{Run: protocol.ConversationRun{Status: "stopping"}}
		view := childView(nil, child, session, "en")
		if !view.Status.Active() || view.Model != "captured-child" || view.Effort != "high" {
			t.Fatal(view)
		}
		child.Run.Status = "continued"
		if view := childView(nil, child, session, "en"); view.Status != conversation.ChildContinued || view.Status.Active() {
			t.Fatal(view)
		}
		started, finished := int64(1000), int64(66000)
		child.Run.StartedMs, child.Run.FinishedMs = &started, &finished
		if elapsed := childElapsed(child.Run, time.UnixMilli(999000)); elapsed != "1m05s" {
			t.Fatal("finished child elapsed used the UI clock", elapsed)
		}
		child.Run.Status = "stopping"
		if elapsed := childElapsed(child.Run, time.UnixMilli(4000)); elapsed != "3s" {
			t.Fatal("active child elapsed ignored the UI clock", elapsed)
		}
		if elapsed := childElapsed(child.Run, time.UnixMilli(0)); elapsed != "0s" {
			t.Fatal("negative elapsed", elapsed)
		}
		origin = nil
		if delegated(session) {
			t.Fatal("explicit null delegation made a main session readonly")
		}
	})
}

func TestNewDraftDefaultsToSingleModelAndRestoresOnTeamSwitch(t *testing.T) {
	node, provider := protocol.NodeID{1}, protocol.ProviderID{2}
	teamID, roleID := protocol.TeamID{3}, protocol.RoleID{4}
	singleID := modelKey(provider, "claude-sonnet-5-5")
	teamLeadID := modelKey(provider, "claude-opus-5-5")

	snapshot := protocol.DefaultSnapshot()
	snapshot.Node = node
	snapshot.Providers = []protocol.ConversationProvider{{
		ID:      provider,
		Name:    "Anthropic",
		Enabled: true,
		Models: []protocol.ConversationModel{
			{ID: "claude-sonnet-5-5", Reasoning: true, Efforts: []protocol.Effort{{Kind: "low"}, {Kind: "high"}}, DefaultEffort: protocol.Effort{Kind: "low"}},
			{ID: "claude-opus-5-5", Reasoning: true, Efforts: []protocol.Effort{{Kind: "low"}, {Kind: "high"}}, DefaultEffort: protocol.Effort{Kind: "high"}},
		},
	}}
	role := protocol.DefaultRoleProfile()
	role.ID, role.Name = roleID, "Lead Engineer"
	snapshot.Roles = []protocol.RoleProfile{role}
	team := protocol.DefaultTeamProfile()
	team.ID, team.Name, team.Members, team.Lead = teamID, "Product Team", []protocol.RoleID{roleID}, &roleID
	team.Model = &protocol.RoleModel{Provider: provider, Model: "claude-opus-5-5", Effort: &protocol.Effort{Kind: "high"}}
	snapshot.Teams = []protocol.TeamProfile{team}

	controller := client.New(&conversationTestTransport{snapshot: snapshot})
	if err := controller.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer controller.Close()

	prefs := &preferences.Store{Data: preferences.Default()}
	prefs.Data.Composer = &preferences.Composer{
		Team: teamID.String(),
		Model: &preferences.Model{
			Source:   node,
			Provider: provider,
			Model:    "claude-opus-5-5",
			Effort:   protocol.Effort{Kind: "high"},
		},
		SingleModel: &preferences.Model{
			Source:   node,
			Provider: provider,
			Model:    "claude-sonnet-5-5",
			Effort:   protocol.Effort{Kind: "high"},
		},
	}

	r := &Runtime{
		controller:          controller,
		ctx:                 t.Context(),
		Preferences:         prefs,
		teams:               newTeamState(),
		composerInitialized: map[string]bool{},
		composerRevisions:   map[string]uint64{},
		composerObserved:    map[string]string{},
		composerSaving:      map[string]bool{},
		composerBases:       map[*composer.State]protocol.SessionConfig{},
	}

	cv := &viewmodel.Conversation{ID: "draft/new", Node: node.String()}
	comp := composer.New(singleID)
	comp.Effort = 1
	ctx := &composer.Context{Models: []composer.Model{
		{ID: singleID, Name: "Claude Sonnet 5.5", Reasoning: true, Efforts: []string{"low", "high"}, DefaultEffort: "low"},
		{ID: teamLeadID, Name: "Claude Opus 5.5", Reasoning: true, Efforts: []string{"low", "high"}, DefaultEffort: "high"},
	}}

	r.projectTeamComposer(cv, comp, ctx, "en")
	if comp.Team != "" {
		t.Fatalf("new draft jumped to team %q instead of starting in single-model mode", comp.Team)
	}
	if len(ctx.Teams) < 2 || ctx.Teams[1].Lead != "Lead Engineer" {
		t.Fatalf("team catalog missing Lead summary: %+v", ctx.Teams)
	}

	// Switching to a team with a lead model changes the active draft model;
	// switching back to single model restores the previous single-model choice.
	if !comp.SelectTeam(teamID.String()) {
		t.Fatal("failed to select team")
	}
	if comp.Team != teamID.String() || comp.Model != teamLeadID {
		t.Fatalf("selecting team left team=%q model=%q", comp.Team, comp.Model)
	}
	if !comp.SelectTeam("") {
		t.Fatal("failed to switch back to single model")
	}
	if comp.Team != "" || comp.Model != singleID || comp.Effort != 1 {
		t.Fatalf("switching back to single model did not restore choice: team=%q model=%q effort=%v", comp.Team, comp.Model, comp.Effort)
	}
}
func TestSetSessionTeamRevisionConflictRetriesAndClearsStaleSelection(t *testing.T) {
	provider := protocol.NewProviderID()
	leadID := protocol.NewRoleID()
	teamID := protocol.NewTeamID()
	sessID := protocol.NewSessionID()
	baseConfig := protocol.DefaultSessionConfig()
	baseConfig.Provider, baseConfig.Model = provider, "model-a"

	initialSession := protocol.Session{
		ID:       sessID,
		Revision: 2,
		Config:   baseConfig,
		Roles:    protocol.DefaultRoleSnapshot(),
	}
	fresherSession := initialSession
	fresherSession.Revision = 3

	attempts := 0
	transport := &conversationTestTransport{
		snapshot: protocol.Snapshot{
			Node: protocol.NodeID{1},
			Providers: []protocol.ConversationProvider{{
				ID:           provider,
				Enabled:      true,
				DefaultModel: "model-a",
				Models:       []protocol.ConversationModel{{ID: "model-a"}},
			}},
			Roles: []protocol.RoleProfile{{
				ID: leadID, Key: "lead", Name: "Lead", Revision: 1,
				Model: &protocol.RoleModel{Provider: provider, Model: "model-a"},
			}},
			Teams: []protocol.TeamProfile{{
				ID: teamID, Key: "team-a", Name: "Team A", Lead: &leadID, Members: []protocol.RoleID{leadID}, Revision: 5,
			}},
			Sessions: []protocol.Session{initialSession},
		},
	}
	transport.handle = func(req protocol.Request) (link.Response, bool) {
		if req.Command.Kind != "set_session_team" {
			return link.Response{}, false
		}
		attempts++
		payload := req.Command.Data.(protocol.CommandSetSessionExecutionPayload)
		if payload.ExpectedRevision == 2 {
			return link.Response{Fault: &protocol.Fault{Code: protocol.ErrorCodeRevisionConflict, Message: "session revision changed"}}, true
		}
		updated := fresherSession
		updated.Revision = 4
		updated.Roles = protocol.RoleSnapshot{
			Execution: protocol.ConversationExecutionTeam,
			Team:      &protocol.TeamReference{ID: teamID, Revision: 5},
			Profiles:  []protocol.RoleProfile{{ID: leadID, Key: "lead", Name: "Lead", Revision: 1}},
		}
		return link.Response{Output: protocol.Output{Kind: "session", Data: updated}}, true
	}

	local := client.New(transport)
	if err := local.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	r, err := New(t.Context(), local, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	drain := func() {
		tester := ui.NewTester(func(c *ui.Context) {
			for {
				r.mu.Lock()
				if len(r.queue) == 0 {
					r.mu.Unlock()
					break
				}
				pending := r.queue
				r.queue = nil
				r.mu.Unlock()
				for _, fn := range pending {
					fn(c)
				}
			}
		}, 120, 120)
		r.workers.Wait()
		tester.Frame()
		r.workers.Wait()
		tester.Frame()
	}

	// Case 1: session revision advances while set_session_team is in flight -> retries once and succeeds.
	comp := composer.New(modelKey(provider, "model-a"))
	comp.Team = teamID.String()
	staleTeamRev := uint64(4)
	r.teams.composers[sessID.String()] = &teamComposer{
		composer:  comp,
		revision:  2,
		selecting: true,
		selection: &protocol.TeamSelection{ID: teamID, Revision: &staleTeamRev},
	}
	r.admittedSessions[sessID.String()] = fresherSession

	succeeded := false
	r.withComposerTeam(initialSession, comp, func(protocol.Session) { succeeded = true })
	drain()
	if !succeeded || attempts != 2 {
		t.Fatalf("expected single retry to succeed: succeeded=%v attempts=%d", succeeded, attempts)
	}

	// Case 2: persistent revision_conflict with no fresher revision clears selecting/selection instead of looping.
	attempts = 0
	transport.handle = func(req protocol.Request) (link.Response, bool) {
		if req.Command.Kind != "set_session_team" {
			return link.Response{}, false
		}
		attempts++
		return link.Response{Fault: &protocol.Fault{Code: protocol.ErrorCodeRevisionConflict, Message: "conflict"}}, true
	}
	delete(r.admittedSessions, sessID.String())
	teamRev := uint64(5)
	state := &teamComposer{
		composer:  comp,
		revision:  2,
		selecting: true,
		selection: &protocol.TeamSelection{ID: teamID, Revision: &teamRev},
	}
	r.teams.composers[sessID.String()] = state
	succeeded = false
	r.withComposerTeam(initialSession, comp, func(protocol.Session) { succeeded = true })
	drain()
	if succeeded || attempts != 1 {
		t.Fatalf("expected definite failure without loop: succeeded=%v attempts=%d", succeeded, attempts)
	}
	if state.selecting || state.selection != nil {
		t.Fatalf("expected stale selecting/selection cleared on failure, got selecting=%v selection=%+v", state.selecting, state.selection)
	}

	// Case 3: set_session_team returning not_found from server reconciles stale team selection so next send does not loop.
	attempts = 0
	comp.Team = teamID.String()
	transport.handle = func(req protocol.Request) (link.Response, bool) {
		if req.Command.Kind != "set_session_team" {
			return link.Response{}, false
		}
		attempts++
		return link.Response{Fault: &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "team does not exist"}}, true
	}
	r.teams.composers[sessID.String()] = &teamComposer{
		composer:  comp,
		revision:  2,
		selecting: true,
		selection: &protocol.TeamSelection{ID: teamID, Revision: &teamRev},
	}
	succeeded = false
	r.withComposerTeam(initialSession, comp, func(protocol.Session) { succeeded = true })
	drain()
	if succeeded || attempts != 1 {
		t.Fatalf("expected not_found failure without loop: succeeded=%v attempts=%d", succeeded, attempts)
	}
	if comp.Team == teamID.String() {
		t.Fatalf("expected deleted team %s to be cleared from composer after server not_found, got %q", teamID, comp.Team)
	}

	// Case 4: local snapshot missing the selected team clears stale composer team/selecting state without looping.
	attempts = 0
	deletedTeamID := protocol.NewTeamID()
	comp.Team = deletedTeamID.String()
	missingState := &teamComposer{
		composer:  comp,
		revision:  2,
		selecting: true,
		selection: &protocol.TeamSelection{ID: deletedTeamID, Revision: &teamRev},
	}
	r.teams.composers[sessID.String()] = missingState
	succeeded = false
	r.withComposerTeam(initialSession, comp, func(protocol.Session) { succeeded = true })
	drain()
	if succeeded || attempts != 0 {
		t.Fatalf("expected local not_found failure without server call: succeeded=%v attempts=%d", succeeded, attempts)
	}
	if comp.Team == deletedTeamID.String() {
		t.Fatalf("expected deleted team %s to be cleared from composer after local not_found, got %q", deletedTeamID, comp.Team)
	}
	if missingState.selecting || missingState.selection != nil {
		t.Fatalf("expected stale selecting/selection cleared on local not_found, got selecting=%v selection=%+v", missingState.selecting, missingState.selection)
	}
}

func TestJSONRoundTrippedDirectoryRoleAndDefaultGroupNeverSendSetSessionTeam(t *testing.T) {
	roleID := protocol.NewRoleID()
	roleProfile := protocol.RoleProfile{ID: roleID, Key: "general-assistant", Name: "Assistant", Revision: 1}

	// Simulate wire JSON deserialization where ConversationAssociation.Directory (json:"-") is empty.
	roleSession := protocol.Session{
		ID:       protocol.NewSessionID(),
		Revision: 2,
		Association: &protocol.ConversationAssociation{
			Namespace: protocol.DirectoryNamespace,
			Kind:      "bot_desk",
			ID:        roleID.String(),
		},
		Roles: protocol.RoleSnapshot{
			Profiles: []protocol.RoleProfile{roleProfile},
		},
	}
	if !isDirectoryRoleSession(roleSession) {
		t.Fatal("expected JSON-deserialized directory role session (Directory==\"\") to match isDirectoryRoleSession")
	}
	if isFixedRosterSession(roleSession) {
		t.Fatal("directory role session must not be marked fixed-roster team")
	}

	defaultGroupSession := protocol.Session{
		ID:       protocol.NewSessionID(),
		Revision: 1,
		Association: &protocol.ConversationAssociation{
			Namespace: protocol.DirectoryNamespace,
			Kind:      "squad_desk",
			ID:        protocol.DefaultTeamContactID,
		},
		Roles: protocol.RoleSnapshot{
			Execution: protocol.ConversationExecutionTeam,
		},
	}
	if !isDefaultDirectoryTeamSession(defaultGroupSession) || !isFixedRosterSession(defaultGroupSession) {
		t.Fatal("expected JSON-deserialized default group session (Directory==\"\") to match isDefaultDirectoryTeamSession and isFixedRosterSession")
	}

	ordinaryModelSession := protocol.Session{
		ID:       protocol.NewSessionID(),
		Revision: 1,
		Association: &protocol.ConversationAssociation{
			Namespace: "studio",
			Kind:      "docs",
			ID:        "default",
		},
		Roles: protocol.RoleSnapshot{
			Execution: protocol.ConversationExecutionModel,
		},
	}
	if isDefaultDirectoryTeamSession(ordinaryModelSession) || isFixedRosterSession(ordinaryModelSession) {
		t.Fatal("ordinary model-mode session with ID=\"default\" must not match default directory team session")
	}

	var sentTeamCalls int
	transport := &conversationTestTransport{
		snapshot: protocol.Snapshot{
			Node:     protocol.NodeID{1},
			Roles:    []protocol.RoleProfile{roleProfile},
			Sessions: []protocol.Session{roleSession, defaultGroupSession},
		},
		handle: func(req protocol.Request) (link.Response, bool) {
			if req.Command.Kind == "set_session_team" {
				sentTeamCalls++
				return link.Response{Fault: &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "the directory recipient is fixed"}}, true
			}
			return link.Response{}, false
		},
	}
	local := client.New(transport)
	if err := local.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	r, err := NewWithPreferences(t.Context(), local, preferences.Open(filepath.Join(t.TempDir(), "prefs.json")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	r.initTeams()

	comp := composer.New("")
	comp.Team = defaultTeamID
	r.teams.composers[roleSession.ID.String()] = &teamComposer{
		composer:  comp,
		revision:  2,
		selecting: true,
	}
	succeeded := false
	r.withComposerTeam(roleSession, comp, func(protocol.Session) { succeeded = true })
	if sentTeamCalls != 0 || !succeeded {
		t.Fatalf("directory role session must not send set_session_team: sent=%d succeeded=%v", sentTeamCalls, succeeded)
	}

	groupComp := composer.New("")
	groupComp.Team = defaultTeamID
	r.teams.composers[defaultGroupSession.ID.String()] = &teamComposer{
		composer:  groupComp,
		revision:  1,
		selecting: true,
	}
	succeeded = false
	r.withComposerTeam(defaultGroupSession, groupComp, func(protocol.Session) { succeeded = true })
	if sentTeamCalls != 0 || !succeeded {
		t.Fatalf("default group session must not send set_session_team: sent=%d succeeded=%v", sentTeamCalls, succeeded)
	}
}

func TestConversationActionsMessageInputKeepsTurnContextOutOfVisibleText(t *testing.T) {
	t.Parallel()
	actions := &conversationActions{
		turnContext:  func() string { return "  Active mode: writing  " },
		extraContext: "Extra note",
	}
	input := actions.messageInput(composer.Message{Text: "Write an introduction"})
	if input.Text != "Write an introduction" {
		t.Fatalf("visible Text polluted: %q", input.Text)
	}
	if input.Context != "Active mode: writing\n\nExtra note" {
		t.Fatalf("hidden Context = %q", input.Context)
	}
}
