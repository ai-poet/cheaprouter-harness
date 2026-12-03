package node

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestInstallTeamTemplate(t *testing.T) {
	node := nodeFixture(t)
	ctx := t.Context()
	listRoles := func(caller protocol.NodeID) []protocol.RoleProfile {
		t.Helper()
		reply := dispatchFixture(t, node, caller, protocol.NewRequest(node.ID(), protocol.Command{Kind: "list_roles"}))
		if reply.Fault != nil {
			t.Fatal(reply.Fault)
		}
		return reply.Output.Data.([]protocol.RoleProfile)
	}
	request := func(key string) protocol.Request {
		return protocol.NewRequest(node.ID(), protocol.Command{Kind: "install_team_template", Data: protocol.InstallTeamTemplate{Key: key}})
	}
	install := func(caller protocol.NodeID, req protocol.Request) protocol.TeamProfile {
		t.Helper()
		reply := dispatchFixture(t, node, caller, req)
		if reply.Fault != nil || reply.Output.Kind != "team" {
			t.Fatalf("install: %+v", reply)
		}
		switch team := reply.Output.Data.(type) {
		case protocol.TeamProfile:
			return team
		case *protocol.TeamProfile:
			return *team
		default:
			t.Fatalf("unexpected team payload %T", team)
			return protocol.TeamProfile{}
		}
	}
	original := protocol.DefaultRoleProfile()
	original.ID, original.Key, original.Name = protocol.NewRoleID(), "implement", "My implementer"
	original = commandFixture(t, node, protocol.Command{Kind: "put_role", Data: protocol.CommandPutRolePayload{Role: original}}).Data.(protocol.RoleProfile)
	before := listRoles(node.ID())
	req := request("delivery-squad")
	team := install(node.ID(), req)
	if team.Key != "delivery-squad" || team.Revision != 1 || len(team.Members) != 3 || team.Lead == nil || *team.Lead != original.ID || team.Members[0] != original.ID {
		t.Fatalf("installed team = %+v", team)
	}
	for _, retry := range []protocol.Request{req, request("delivery-squad")} {
		if got := install(node.ID(), retry); !reflect.DeepEqual(got, team) {
			t.Fatalf("repeat install = %+v, want %+v", got, team)
		}
	}
	roles := listRoles(node.ID())
	if len(roles) != len(before)+2 || !slices.ContainsFunc(roles, func(a protocol.RoleProfile) bool { return reflect.DeepEqual(a, original) }) {
		t.Fatalf("install did not create only the missing Bots: %+v", roles)
	}
	var count int
	err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		return db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE
			(json_extract(body,'$.kind')='team_changed' AND json_extract(body,'$.data.id')=?1)
			OR (json_extract(body,'$.kind')='role_changed' AND json_extract(body,'$.data.id') IN (?2,?3))`,
			team.ID.String(), team.Members[1].String(), team.Members[2].String()).Scan(&count)
	})
	if err != nil || count != 3 {
		t.Fatalf("install events = %d, %v; want one per changed record", count, err)
	}
	if reply := dispatchFixture(t, node, node.ID(), request("not-a-template")); reply.Fault == nil || reply.Fault.Code != protocol.ErrorCodeInvalidRequest {
		t.Fatalf("unknown template: %+v", reply)
	}
	peer := protocol.NodeID{36}
	if err := node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error {
		return store.PairLinkPeer(ctx, db, peer, link.DirectionController)
	}); err != nil {
		t.Fatal(err)
	}
	personal := install(peer, request("delivery-squad"))
	if personal.ID == team.ID || len(personal.Members) != 3 || slices.ContainsFunc(personal.Members, func(id protocol.RoleID) bool { return slices.Contains(team.Members, id) }) {
		t.Fatalf("another user's team reused local identities: %+v", personal)
	}
	if got := listRoles(node.ID()); !reflect.DeepEqual(got, roles) {
		t.Fatalf("another user's install changed the local catalog: %+v", got)
	}
}

func TestTeamSettingsAndStartsWithoutDefaults(t *testing.T) {
	stream, err := os.ReadFile("agent/model/testdata/responses-text.sse")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(stream)
	}))
	t.Cleanup(server.Close)
	node := nodeFixture(t)
	do := func(kind string, payload any) any {
		t.Helper()
		return commandFixture(t, node, protocol.Command{Kind: kind, Data: payload}).Data
	}
	reject := func(kind string, payload any, code protocol.ErrorCode) *protocol.Fault {
		t.Helper()
		response := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{Kind: kind, Data: payload}))
		if response.Fault == nil || response.Fault.Code != code {
			t.Fatalf("%s fault = %+v, want %s", kind, response.Fault, code)
		}
		return response.Fault
	}
	provider := protocol.DefaultConversationProvider()
	provider.ID, provider.Name, provider.Enabled = protocol.NewProviderID(), "Team fixture", true
	provider.Api, provider.Authentication, provider.Endpoint = protocol.ConversationModelApiResponses, protocol.AuthenticationApiKey, server.URL+"/v1"
	for _, id := range []string{"explicit", "role", "saved-override", "request-override"} {
		model := protocol.DefaultConversationModel()
		model.ID, model.Context, model.Output = id, 65536, 4096
		provider.Models = append(provider.Models, model)
	}
	provider.DefaultModel = "explicit"
	secret := protocol.NewSecret("fixture-key")
	do("save_provider", protocol.CommandSaveProviderPayload{Provider: provider, Secret: &secret})
	if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
		_, err := db.ExecContext(t.Context(), "DELETE FROM defaults")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	explicit := protocol.RoleModel{Provider: provider.ID, Model: "explicit"}
	roleModel := protocol.RoleModel{Provider: provider.ID, Model: "role"}
	saved := protocol.RoleModel{Provider: provider.ID, Model: "saved-override"}
	override := protocol.RoleModel{Provider: provider.ID, Model: "request-override"}
	putRole := func(key string, model *protocol.RoleModel) protocol.RoleProfile {
		t.Helper()
		role := protocol.DefaultRoleProfile()
		role.ID, role.Key, role.Name, role.Model = protocol.NewRoleID(), key, key, model
		return do("put_role", protocol.CommandPutRolePayload{Role: role}).(protocol.RoleProfile)
	}
	plain := putRole("plain", nil)
	lead := putRole("lead", &roleModel)
	team := protocol.DefaultTeamProfile()
	team.ID, team.Key, team.Name = protocol.NewTeamID(), "fixture-team", "Fixture Team"
	team.Members, team.Lead = []protocol.RoleID{plain.ID, lead.ID}, &lead.ID
	team.MemberModels = map[protocol.RoleID]protocol.RoleModel{lead.ID: saved}
	bad := team
	bad.Members = []protocol.RoleID{lead.ID, lead.ID}
	reject("put_team", protocol.CommandPutTeamPayload{Team: bad}, protocol.ErrorCodeInvalidRequest)
	bad = team
	notMember := protocol.NewRoleID()
	bad.Lead = &notMember
	reject("put_team", protocol.CommandPutTeamPayload{Team: bad}, protocol.ErrorCodeInvalidRequest)
	bad = team
	bad.Members = append(slices.Clone(team.Members), notMember)
	reject("put_team", protocol.CommandPutTeamPayload{Team: bad}, protocol.ErrorCodeNotFound)
	bad = team
	bad.MemberModels = map[protocol.RoleID]protocol.RoleModel{notMember: saved}
	reject("put_team", protocol.CommandPutTeamPayload{Team: bad}, protocol.ErrorCodeInvalidRequest)
	bad.MemberModels = map[protocol.RoleID]protocol.RoleModel{lead.ID: {Provider: provider.ID, Model: "not-advertised"}}
	reject("put_team", protocol.CommandPutTeamPayload{Team: bad}, protocol.ErrorCodeNotConfigured)
	team = do("put_team", protocol.CommandPutTeamPayload{Team: team}).(protocol.TeamProfile)
	reject("put_team", protocol.CommandPutTeamPayload{Team: team}, protocol.ErrorCodeRevisionConflict)
	ref := &protocol.TeamSelection{ID: team.ID, Revision: &team.Revision}

	draft := protocol.DefaultConversationStart()
	draft.Title, draft.Message.Text = "Team start fixture", "Say hello"
	if got := reject("start_session", draft, protocol.ErrorCodeNotConfigured); got.ConfigurationReason() != protocol.ConfigurationDefaultsMissing {
		t.Fatalf("ordinary start without defaults: %v", got)
	}
	start := func(draft protocol.ConversationStart, want protocol.RoleModel) protocol.Session {
		t.Helper()
		turn := do("start_session", draft).(protocol.QueuedTurn)
		var session protocol.Session
		if err := node.profile.Store.Node.Read(t.Context(), func(db *sql.Conn) error {
			var err error
			session, err = store.ReadSession(t.Context(), db, turn.Session)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if session.Config.Provider != want.Provider || session.Config.Model != want.Model {
			t.Fatalf("session model = %s/%q, want %s/%q", session.Config.Provider, session.Config.Model, want.Provider, want.Model)
		}
		return session
	}
	modelDraft := draft
	modelDraft.Execution, modelDraft.Model = protocol.ConversationExecutionModel, &explicit
	start(modelDraft, explicit)
	roleDraft := draft
	roleDraft.Role = &protocol.RoleReference{ID: lead.ID, Revision: lead.Revision}
	if got := start(roleDraft, roleModel).Roles.Profiles; len(got) != 1 || got[0].ID != lead.ID {
		t.Fatalf("selected role capture = %+v", got)
	}
	teamDraft := draft
	teamDraft.Team = ref
	if got := start(teamDraft, saved).Roles.Models; !reflect.DeepEqual(got, team.MemberModels) {
		t.Fatalf("saved member models not captured: %+v", got)
	}
	teamDraft.Models = map[protocol.RoleID]protocol.RoleModel{lead.ID: override}
	if got := start(teamDraft, override).Roles.Models; !reflect.DeepEqual(got, teamDraft.Models) {
		t.Fatalf("request member override not captured: %+v", got)
	}
	selected := protocol.DefaultSessionConfig()
	selected.Provider, selected.Model = explicit.Provider, explicit.Model
	selected.Mode, selected.Permission = protocol.WorkModeCode, protocol.PermissionAsk
	idle := do("create_session", protocol.CommandCreateSessionPayload{Config: &selected}).(protocol.Session)
	changed := do("set_session_team", protocol.CommandSetSessionExecutionPayload{
		Session: idle.ID, ExpectedRevision: idle.Revision, Execution: protocol.ConversationExecutionTeam, Team: ref,
	}).(protocol.Session)
	if changed.Config.Model != saved.Model || !reflect.DeepEqual(changed.Roles.Models, team.MemberModels) {
		t.Fatalf("set_session_team did not apply the saved lead and roster models: %+v", changed)
	}
	teamDraft.UseExplicitConfig, teamDraft.Config = true, &selected
	start(teamDraft, explicit)
	stale := team.Revision - 1
	teamDraft.Team = &protocol.TeamSelection{ID: team.ID, Revision: &stale}
	reject("start_session", teamDraft, protocol.ErrorCodeRevisionConflict)

	first := team
	first.Lead = &plain.ID
	team = do("put_team", protocol.CommandPutTeamPayload{Team: first, ExpectedRevision: team.Revision}).(protocol.TeamProfile)
	// With no configured model on the lead, use the next member's saved model.
	teamDraft.Config, teamDraft.UseExplicitConfig, teamDraft.Models = nil, false, nil
	teamDraft.Team = ref
	start(teamDraft, saved)

	team.Model = &explicit
	team = do("put_team", protocol.CommandPutTeamPayload{Team: team, ExpectedRevision: team.Revision}).(protocol.TeamProfile)
	start(teamDraft, explicit)

	team.Lead = &lead.ID
	team = do("put_team", protocol.CommandPutTeamPayload{Team: team, ExpectedRevision: team.Revision}).(protocol.TeamProfile)
	do("remove_role", protocol.CommandRemoveRolePayload{Role: lead.ID, ExpectedRevision: lead.Revision})
	teams := do("list_teams", nil).([]protocol.TeamProfile)
	if len(teams) != 1 || teams[0].Revision != team.Revision+1 || teams[0].Lead != nil || !slices.Equal(teams[0].Members, []protocol.RoleID{plain.ID}) || len(teams[0].MemberModels) != 0 {
		t.Fatalf("removing the lead did not prune its settings: %+v", teams)
	}
	reject("remove_team", protocol.CommandRemoveTeamPayload{Team: team.ID, ExpectedRevision: team.Revision}, protocol.ErrorCodeRevisionConflict)
	do("remove_team", protocol.CommandRemoveTeamPayload{Team: team.ID, ExpectedRevision: teams[0].Revision})
	teamDraft.Team = ref
	reject("start_session", teamDraft, protocol.ErrorCodeNotFound)
}
