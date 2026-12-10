package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestBotLibraryCommandContracts(t *testing.T) {
	role := NewRoleID()
	for _, tc := range []struct {
		kind    string
		input   any
		durable bool
	}{
		{"read_bot_memory", &ReadBotMemory{Role: role}, false},
		{"save_bot_memory", &SaveBotMemory{Role: role, ExpectedRevision: new(uint64), Text: new(string)}, true},
		{"undo_bot_memory", &UndoBotMemory{Role: role, ExpectedRevision: new(uint64)}, true},
		{"read_role_skills", &ReadRoleSkills{Role: role}, false},
		{"put_role_skill", &PutRoleSkill{Role: role, ExpectedRevision: new(uint64), Skill: &RoleSkill{ID: "notes", Name: "Notes", Description: "Take notes", Content: "# Notes"}}, true},
		{"remove_role_skill", &RemoveRoleSkill{Role: role, ExpectedRevision: new(uint64), SkillID: "notes"}, true},
		{"set_role_skill_enabled", &SetRoleSkillEnabled{Role: role, ExpectedRevision: new(uint64), SkillID: "notes", Enabled: new(bool)}, true},
		{"install_role_skill", &InstallRoleSkill{Role: role, ExpectedRevision: new(uint64), GlobalSkillID: "builtin:image-generation"}, true},
		{"install_team_template", &InstallTeamTemplate{Key: "explore"}, true},
		{"install_bot_template", &InstallBotTemplate{Key: "assistant"}, true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			body, err := json.Marshal(Command{Kind: tc.kind, Data: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			var cmd Command
			if err := DecodeAs(PeerCommand, body, &cmd); err != nil {
				t.Fatal(err)
			}
			if cmd.Durable() != tc.durable || !reflect.DeepEqual(cmd.Data, tc.input) {
				t.Fatalf("round trip changed command: %s -> %#v", body, cmd)
			}
			if err := DecodeAs(PeerCommand, []byte(`{"kind":"`+tc.kind+`","data":{}}`), &cmd); err == nil {
				t.Fatal("empty command unexpectedly decoded")
			}
		})
	}
	if err := DecodeAs(PeerCommand, []byte(`{"kind":"save_bot_memory","data":{"role":"`+role.String()+`","expected_revision":0,"text":null}}`), new(Command)); err == nil {
		t.Fatal("null text was treated as an explicit empty edit")
	}
	if err := DecodeAs(PeerCommand, []byte(`{"kind":"set_role_skill_enabled","data":{"role":"`+role.String()+`","skill_id":"notes","enabled":null,"expected_revision":0}}`), new(Command)); err == nil {
		t.Fatal("null enabled was treated as an explicit toggle")
	}
}

func TestBotAssociationWireDoesNotVerifyDirectory(t *testing.T) {
	base := `{"namespace":"fixture","kind":"discussion","id":"one"}`
	var association ConversationAssociation
	if err := json.Unmarshal([]byte(base), &association); err != nil {
		t.Fatal(err)
	}
	if body, err := json.Marshal(association); err != nil || string(body) != base {
		t.Fatalf("old association changed: %s (%v)", body, err)
	}
	bot, team := NewRoleID(), NewTeamID()
	association.Bot, association.Team, association.Directory = &bot, &team, "bound"
	body, err := json.Marshal(association)
	if err != nil || strings.Contains(string(body), "bound") {
		t.Fatalf("verified directory escaped Node context: %s (%v)", body, err)
	}
	body = append(body[:len(body)-1], []byte(`,"directory":"requested"}`)...)
	if err := DecodeAs(PeerCommand, body, &association); err != nil {
		t.Fatal(err)
	}
	if association.IsDirectoryDiscussion() || association.RequestedDirectory != "requested" || association.Bot == nil || *association.Bot != bot || association.Team == nil || *association.Team != team {
		t.Fatalf("unexpected association: %+v", association)
	}
}

func TestBotRosterContractFields(t *testing.T) {
	role := DefaultRoleProfile()
	team := DefaultTeamProfile()
	assertRoundTrip := func(value, out any, keys ...string) {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range keys {
			if !strings.Contains(string(body), `"`+key+`":`) {
				t.Fatalf("%s is missing from %s", key, body)
			}
		}
		if err := json.Unmarshal(body, out); err != nil || !reflect.DeepEqual(value, reflect.ValueOf(out).Elem().Interface()) {
			t.Fatalf("roster round trip changed %s (%v)", body, err)
		}
	}
	for _, v := range []any{role, team} {
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"catalog", "bot_skills", "lead", "member_models"} {
			if strings.Contains(string(body), `"`+key+`":`) {
				t.Fatalf("empty field %s unexpectedly present in %s", key, body)
			}
		}
	}
	disabled := false
	role.ID = NewRoleID()
	role.Catalog = &RoleCatalogOrigin{ID: "explore", Version: "1.0.0"}
	role.BotSkills = []RoleSkillSummary{{ID: "notes", Name: "Notes", Description: "Take notes", Origin: RoleSkillOriginInstalled, Enabled: &disabled}}
	if role.BotSkills[0].IsEnabled() || !(RoleSkillSummary{ID: "default"}).IsEnabled() {
		t.Fatal("unexpected RoleSkillSummary.IsEnabled behavior")
	}
	assertRoundTrip(role, new(RoleProfile), "catalog", "bot_skills")
	team.ID = NewTeamID()
	team.Members = []RoleID{role.ID}
	team.Lead = &role.ID
	team.MemberModels = map[RoleID]RoleModel{role.ID: {Provider: NewProviderID(), Model: "fixture"}}
	assertRoundTrip(team, new(TeamProfile), "lead", "member_models")
}
