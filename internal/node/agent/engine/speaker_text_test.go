package engine

import (
	"database/sql"
	"testing"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestSpeakerTextBlocks(t *testing.T) {
	part := func(id, value string) fantasy.StreamPart {
		return fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: id, Delta: value}
	}
	for _, named := range []bool{false, true} {
		m := &scriptedModel{scripts: []script{response(
			part("one", "[Spe"), part("two", "[Speaker: Planner]\r"),
			part("one", "aker: Planner] First"), part("two", "\nSecond"),
			part("three", "[Speaker: incomplete"), finish(),
		)}}
		f := newFixture(t, m)
		if named {
			if err := f.db.Node.Write(f.ctx, func(db *sql.Conn) error {
				user, err := store.LocalUser(f.ctx, db)
				if err != nil {
					return err
				}
				ctx := store.WithUser(f.ctx, user)
				role := protocol.DefaultRoleProfile()
				role.ID, role.Key, role.Name = protocol.NewRoleID(), "planner", "Planner"
				role.Model = &protocol.RoleModel{Provider: f.session.Config.Provider, Model: f.session.Config.Model}
				if _, _, err = store.ExecuteTeamCommand(ctx, db, protocol.Command{Kind: "put_role", Data: &protocol.CommandPutRolePayload{Role: role}}); err != nil {
					return err
				}
				req := protocol.NewRequest(f.node, protocol.Command{Kind: "create_session", Data: &protocol.CommandCreateSessionPayload{Config: &f.session.Config, Association: protocol.NewBotDiscussion(role.ID)}})
				out, _, err := store.ExecuteCommand(ctx, db, f.node, f.node, f.db.Profile, req, store.PreparedPaths{})
				if err == nil {
					f.session = out.Data.(protocol.Session)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		f.start()
		run := f.waitRun(f.submit("Reply"), protocol.ConversationStatusCompleted)
		if (run.Speaker != nil) != named {
			t.Fatalf("unexpected speaker: %+v", run.Speaker)
		}
		records := f.state().Records
		if named {
			mustHaveText(t, records, "First")
			mustHaveText(t, records, "Second")
		} else {
			mustHaveText(t, records, "[Speaker: Planner] First")
			mustHaveText(t, records, "[Speaker: Planner]\r\nSecond")
		}
		mustHaveText(t, records, "[Speaker: incomplete")
	}
}
