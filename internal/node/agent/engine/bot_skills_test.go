package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestBotSkillsFilterEnabled(t *testing.T) {
	enabled, disabled := true, false
	got := filterEnabledBotSkills([]protocol.RoleSkillSummary{
		{ID: "implicit-on", Name: "Implicit", Description: "Default enabled"},
		{ID: "explicit-on", Name: "On", Description: "Explicit enabled", Enabled: &enabled},
		{ID: "explicit-off", Name: "Off", Description: "Disabled", Enabled: &disabled},
	})
	if len(got) != 2 || got[0].ID != "implicit-on" || got[1].ID != "explicit-on" {
		t.Fatalf("filterEnabledBotSkills = %+v", got)
	}
}

func TestBotSkillsEnabledIsolationAndStaticSchema(t *testing.T) {
	language := &scriptedModel{}
	f, parent := delegationFixture(t, language)
	session, turn := spawnBudgetChild(t, f, parent, 8, true)
	own := parent.inv.Turn.Roles.Profiles[0]
	other := protocol.RoleProfile{ID: protocol.NewRoleID(), Key: "second", Name: "Second"}
	enabled, disabled := true, false
	owner := store.WithUser(f.ctx, parent.inv.User)
	if err := f.db.Node.Write(owner, func(db *sql.Conn) error {
		for _, role := range []protocol.RoleProfile{own, other} {
			if _, _, err := store.ExecuteTeamCommand(owner, db, protocol.Command{Kind: "put_role", Data: &protocol.CommandPutRolePayload{Role: role}}); err != nil {
				return err
			}
		}
		roles, err := store.ReadRoles(owner, db)
		if err != nil {
			return err
		}
		var ownSaved, otherSaved protocol.RoleProfile
		for _, r := range roles {
			switch r.ID {
			case own.ID:
				ownSaved = r
			case other.ID:
				otherSaved = r
			}
		}
		ownSaved, err = store.PutRoleSkill(owner, db, ownSaved.ID, ownSaved.Revision, protocol.RoleSkill{
			ID: "alpha-checklist", Name: "Alpha Checklist", Description: "Active private checklist",
			Content: "ALPHA_PRIVATE_BODY", Origin: protocol.RoleSkillOriginInstalled, Enabled: &enabled,
		})
		if err != nil {
			return err
		}
		_, err = store.PutRoleSkill(owner, db, ownSaved.ID, ownSaved.Revision, protocol.RoleSkill{
			ID: "alpha-disabled", Name: "Alpha Disabled", Description: "Disabled private skill",
			Content: "DISABLED_SECRET_BODY", Origin: protocol.RoleSkillOriginInstalled, Enabled: &disabled,
		})
		if err != nil {
			return err
		}
		_, err = store.PutRoleSkill(owner, db, otherSaved.ID, otherSaved.Revision, protocol.RoleSkill{
			ID: "beta-secret", Name: "Beta Secret", Description: "Other bot private skill",
			Content: "BETA_SECRET_BODY", Origin: protocol.RoleSkillOriginInstalled, Enabled: &enabled,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var firstCall fantasy.Call
	language.scripts = []script{
		func(ctx context.Context, prompt fantasy.Call, yield func(fantasy.StreamPart) bool) {
			firstCall = prompt
			response(
				call("own", loadBotSkillTool, `{"skill":"alpha-checklist"}`),
				call("disabled", loadBotSkillTool, `{"skill":"alpha-disabled"}`),
				call("other", loadBotSkillTool, `{"skill":"beta-secret"}`),
				finish(),
			)(ctx, prompt, yield)
		},
		response(text("Checked bot skills."), finish()),
	}
	f.start()
	f.waitRun(turn, protocol.ConversationStatusCompleted)

	// Verify static schema (no dynamic enum) and <bot-skills> filtering.
	foundTool := false
	for _, tool := range firstCall.Tools {
		raw, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"name":"`+loadBotSkillTool+`"`) {
			foundTool = true
			if strings.Contains(string(raw), `"enum"`) {
				t.Fatalf("load_bot_skill schema must not include dynamic enum: %s", raw)
			}
		}
	}
	if !foundTool {
		t.Fatalf("expected %s to be offered to active bot", loadBotSkillTool)
	}
	promptRaw, _ := json.Marshal(firstCall.Prompt)
	if !strings.Contains(string(promptRaw), "alpha-checklist") {
		t.Fatalf("active enabled bot skill missing from prompt: %s", promptRaw)
	}
	if strings.Contains(string(promptRaw), "alpha-disabled") || strings.Contains(string(promptRaw), "beta-secret") {
		t.Fatalf("disabled or foreign bot skill leaked into prompt: %s", promptRaw)
	}

	state, err := f.r.load(f.ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]*canonical.ToolResponse{}
	for _, rec := range state.Records {
		if msg := rec.Message(); msg != nil {
			for _, block := range msg.Content {
				if resp, ok := block.Data.(*canonical.ToolResponse); ok {
					results[resp.ID] = resp
				}
			}
		}
	}
	if results["own"] == nil || results["own"].Status != canonical.ToolSuccess || !strings.Contains(string(results["own"].Result.Value), "ALPHA_PRIVATE_BODY") {
		t.Fatalf("expected own enabled bot skill to load: %+v", results["own"])
	}
	for _, id := range []string{"disabled", "other"} {
		if results[id] == nil || results[id].Status == canonical.ToolSuccess {
			t.Fatalf("expected %s bot skill load to fail: %+v", id, results[id])
		}
		if strings.Contains(string(results[id].Result.Value), "SECRET_BODY") {
			t.Fatalf("%s leaked secret content: %s", id, results[id].Result.Value)
		}
	}
}
