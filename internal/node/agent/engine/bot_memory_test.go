package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestBotMemoryTurnTools(t *testing.T) {
	language := &scriptedModel{}
	f, parent := delegationFixture(t, language)
	session, turn := spawnBudgetChild(t, f, parent, 8, true)
	own := parent.inv.Turn.Roles.Profiles[0]
	other := protocol.RoleProfile{ID: protocol.NewRoleID(), Key: "second", Name: "Second"}
	const privateText, otherText = "private-notebook-canary", "foreign-notebook-canary"
	owner := store.WithUser(f.ctx, parent.inv.User)
	if err := f.db.Node.Write(owner, func(db *sql.Conn) error {
		for _, role := range []protocol.RoleProfile{own, other} {
			if _, _, err := store.ExecuteTeamCommand(owner, db, protocol.Command{Kind: "put_role", Data: &protocol.CommandPutRolePayload{Role: role}}); err != nil {
				return err
			}
		}
		_, err := store.SaveBotMemory(owner, db, other.ID, 0, otherText)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	args := func(role protocol.RoleID, fields string) string {
		return fmt.Sprintf(`{"role":%q%s}`, role.String(), fields)
	}
	language.scripts = []script{
		response(
			call("foreign-read", readBotMemory, args(other.ID, "")),
			call("foreign-write", saveBotMemory, args(other.ID, `,"expected_revision":1,"text":"must not write"`)),
			call("save", saveBotMemory, args(own.ID, `,"expected_revision":0,"text":"`+privateText+`"`)),
			call("read", readBotMemory, args(own.ID, "")),
			finish()),
		func(ctx context.Context, prompt fantasy.Call, yield func(fantasy.StreamPart) bool) {
			result, _ := json.Marshal(prompt.Prompt)
			if !strings.Contains(string(result), privateText) || strings.Contains(string(result), otherText) {
				t.Error("model did not receive exactly its own notebook text")
			}
			response(
				call("stale", undoBotMemory, args(own.ID, `,"expected_revision":0`)),
				call("undo", undoBotMemory, args(own.ID, `,"expected_revision":1`)),
				finish())(ctx, prompt, yield)
		},
		response(text("Notebook checked"), finish()),
	}
	f.start()
	f.waitRun(turn, protocol.ConversationStatusCompleted)
	state, err := f.r.load(f.ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{}
	for _, rec := range state.Records {
		if msg := rec.Message(); msg != nil {
			for _, block := range msg.Content {
				raw, _ := json.Marshal(block.Data)
				if strings.Contains(string(raw), privateText) || strings.Contains(string(raw), otherText) || strings.Contains(string(raw), "must not write") {
					t.Fatal("notebook text leaked into canonical history")
				}
				if result, ok := block.Data.(*canonical.ToolResponse); ok {
					results[result.ID] = string(result.Result.Value)
				}
			}
		}
	}
	for id, code := range map[string]string{"foreign-read": "permission_denied", "foreign-write": "permission_denied", "stale": "revision_conflict"} {
		if !strings.Contains(results[id], code) {
			t.Fatalf("%s receipt = %s, want %s", id, results[id], code)
		}
	}
	if err := f.db.Node.Read(owner, func(db *sql.Conn) error {
		note, err := store.ReadBotMemory(owner, db, own.ID)
		if err != nil || note.Revision != 2 || note.Text != "" || note.CanUndo {
			return fmt.Errorf("own notebook after restore: %+v, %v", note, err)
		}
		note, err = store.ReadBotMemory(owner, db, other.ID)
		if err != nil || note.Revision != 1 || note.Text != otherText {
			return fmt.Errorf("other notebook changed: %+v, %v", note, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBotMemoryRefusesParentAndPluginTurn(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		name := "parent"
		if scoped {
			name = "plugin"
		}
		t.Run(name, func(t *testing.T) {
			f, parent := delegationFixture(t)
			target := protocol.RoleProfile{ID: protocol.NewRoleID(), Key: "child", Name: "Child"}
			parent.inv.Turn.Roles.Profiles = []protocol.RoleProfile{target}
			if scoped {
				_, turn := spawnBudgetChild(t, f, parent, 8, true)
				target = parent.inv.Turn.Roles.Profiles[0]
				// A named delegation inherits the original request. Mark
				// that fixture request as scoped without installing a plugin.
				if err := f.db.Node.Write(f.ctx, func(db *sql.Conn) error {
					_, err := db.ExecContext(f.ctx, "UPDATE requests SET body=json_set(body,'$.plugin',json('{}')) WHERE id=?1", parent.inv.Turn.Request.String())
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if err := f.db.Node.Read(f.ctx, func(db *sql.Conn) error {
					var err error
					parent.botMemoryScoped, err = store.BotMemoryTurnScoped(f.ctx, db, turn)
					return err
				}); err != nil || !parent.botMemoryScoped {
					t.Fatalf("delegated turn did not inherit plugin scope: %v", err)
				}
				parent.childRole = &target
			}
			if err := f.r.captureTools(parent); err != nil {
				t.Fatal(err)
			}
			for _, memoryTool := range []string{readBotMemory, saveBotMemory, undoBotMemory} {
				if findTool(parent.tools, memoryTool) != nil {
					t.Fatalf("%s exposed to %s", memoryTool, t.Name())
				}
			}
			call := canonical.ToolRequest{ID: "forged", Name: saveBotMemory, Arguments: json.RawMessage(fmt.Sprintf(`{"role":%q,"expected_revision":0,"text":"untrusted request"}`, target.ID))}
			if err := f.r.runTools(parent, store.AgentState{}, []canonical.ToolRequest{call}); err != nil {
				t.Fatal(err)
			}
			state := f.state()
			last := state.Records[len(state.Records)-1].Message()
			result, ok := last.Content[0].Data.(*canonical.ToolResponse)
			if !ok || !strings.Contains(string(result.Result.Value), "permission_denied") {
				t.Fatalf("forged write receipt: %+v", last.Content[0].Data)
			}
		})
	}
}
