package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/admission"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestBotSessionAssociationReads(t *testing.T) {
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	bot, team := protocol.NewRoleID(), protocol.NewTeamID()
	bound := protocol.ConversationAssociation{Namespace: "fixture", Kind: "bot", ID: "bound", Bot: &bot, Team: &team, Directory: "bot"}
	var fresh protocol.SessionID
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		if err := insertSessionAssociation(ctx, db, base.ID, bound); err != nil {
			return err
		}
		draft := protocol.DefaultConversationStart()
		draft.Config = &base.Config
		draft.Execution, draft.Title, draft.Message.Text = protocol.ConversationExecutionModel, "Directory hint", "Test"
		draft.Association = &protocol.ConversationAssociation{Namespace: "fixture", Kind: "bot", ID: "requested", Bot: &bot, RequestedDirectory: "bot"}
		request := protocol.NewRequest(node, protocol.Command{Kind: "start_session", Data: &draft})
		body, err := encode(request)
		if err != nil {
			return err
		}
		if _, err := admission.Admit(ctx, db, node, request, body); err != nil {
			return err
		}
		output, _, err := ExecuteAgentCommand(ctx, db, node, storage.Profile, node, request, now)
		if err == nil {
			fresh = output.Data.(protocol.QueuedTurn).Session
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := storage.Node.Read(ctx, func(db *sql.Conn) error {
		requested := protocol.ConversationAssociation{Namespace: "fixture", Kind: "bot", ID: "requested", Bot: &bot}
		want := map[protocol.SessionID]*protocol.ConversationAssociation{base.ID: &bound, fresh: &requested}
		for id, expected := range want {
			session, err := ReadSession(ctx, db, id)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(session.Association, expected) {
				t.Errorf("read session %s: association = %+v, want %+v", id, session.Association, expected)
			}
		}
		sessions, err := ReadSessions(ctx, db)
		if err != nil {
			return err
		}
		for _, session := range sessions {
			if expected, ok := want[session.ID]; ok {
				if !reflect.DeepEqual(session.Association, expected) {
					t.Errorf("batch read session %s: association = %+v, want %+v", session.ID, session.Association, expected)
				}
				delete(want, session.ID)
			}
		}
		if len(want) != 0 {
			t.Errorf("batch read omitted %d sessions", len(want))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBotAssociationSchemaRehearsalAndReopen(t *testing.T) {
	storage, node, session, _, _ := agentHistoryFixture(t, protocol.WorkModeCode)
	profile := storage.Profile
	schemaExecute(t, storage.Node, "INSERT INTO session_associations(session,namespace,kind,identity) VALUES(?1,'legacy','task','one')", session.ID.String())
	schemaExecute(t, storage.Node, `
ALTER TABLE session_associations DROP COLUMN bot;
ALTER TABLE session_associations DROP COLUMN team;
ALTER TABLE session_associations DROP COLUMN directory;
DROP TABLE bot_notes;
DROP TABLE role_skills;`)
	if err := storage.Close(); err != nil {
		t.Fatal(err)
	}
	const columns = "SELECT count(*) FROM pragma_table_info('session_associations') WHERE name IN ('bot','team','directory')"
	const tables = "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('bot_notes','role_skills')"
	for range 2 {
		db := reopenSchemaFixture(t, profile, node)
		if got := schemaInteger(t, db.Node, columns); got != 3 {
			t.Fatalf("found %d added association columns", got)
		}
		if got := schemaInteger(t, db.Node, tables); got != 2 {
			t.Fatalf("found %d added Bot tables", got)
		}
		if err := db.Node.Read(t.Context(), func(conn *sql.Conn) error {
			got, err := ReadSession(t.Context(), conn, session.ID)
			want := &protocol.ConversationAssociation{Namespace: "legacy", Kind: "task", ID: "one"}
			if err == nil && !reflect.DeepEqual(got.Association, want) {
				t.Errorf("legacy association changed: %+v", got.Association)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	backups, err := filepath.Glob(filepath.Join(profile, "storage", "backups", "node-before-upgrade-*", "node.turso"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("wanted one pre-update backup after two opens: %v (%v)", backups, err)
	}
	if got := readOnlySchemaInteger(t, backups[0], columns); got != 0 {
		t.Fatalf("pre-update backup contains %d new association columns", got)
	}
	if got := readOnlySchemaInteger(t, backups[0], tables); got != 0 {
		t.Fatalf("pre-update backup contains %d new Bot tables", got)
	}
}

func TestExecutingBotContextDoesNotInheritAnotherActor(t *testing.T) {
	role := protocol.NewRoleID()
	ctx := WithExecutingBot(context.Background(), role)
	if got, ok := ExecutingBotFromContext(ctx); !ok || got != role {
		t.Fatalf("bound Bot = %v, %v", got, ok)
	}
	if got, ok := ExecutingBotFromContext(WithExecutingBot(ctx, protocol.RoleID{})); ok || got != (protocol.RoleID{}) {
		t.Fatalf("anonymous execution retained a Bot: %v, %v", got, ok)
	}
}
