package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/admission"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestStartupLegacyDataSafety(t *testing.T) {
	t.Parallel()
	profile, node, storage := schemaFixture(t)
	seedLegacyStore(t, storage)
	want := legacyStoreRows(t, storage)
	changeLegacyRequestSchema(t, storage)
	closeLegacyStore(t, storage)

	database := filepath.Join(profile, "storage", "node.turso")
	var backup string
	for range 2 {
		storage = reopenSchemaFixture(t, profile, node)
		checkLegacyStoreRows(t, storage, want)
		closeLegacyStore(t, storage)
		backups, err := filepath.Glob(filepath.Join(filepath.Dir(database), "backups", beforeUpgradePrefix+"*", "node.turso"))
		if err != nil || len(backups) != 1 || backup != "" && backups[0] != backup {
			t.Fatalf("expected the same pre-upgrade backup after each open: %v, %v", backups, err)
		}
		backup = backups[0]
	}
	const legacyColumn = `SELECT count(*) FROM pragma_table_info('requests') WHERE name='legacy_note'`
	if readOnlySchemaInteger(t, backup, legacyColumn) != 1 || readOnlySchemaInteger(t, database, legacyColumn) != 0 {
		t.Fatal("legacy request table was not backed up before reconciliation")
	}

	t.Run("restore pre-upgrade backup", func(t *testing.T) {
		// PrepareRestored operates on unpacked databases; the archive layer is
		// covered separately by the Node backup round-trip test.
		staging := t.TempDir()
		directory := filepath.Join(staging, "storage")
		if err := core.PrivateDirectory(directory); err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		for _, source := range []string{backup, filepath.Join(profile, "storage", "knowledge.turso")} {
			if err := copyDatabase(ctx, source, filepath.Join(directory, filepath.Base(source))); err != nil {
				t.Fatal(err)
			}
		}
		retained, err := PrepareRestored(ctx, staging, node, profile, staging)
		if err != nil {
			t.Fatal(err)
		}
		archives, err := filepath.Glob(filepath.Join(directory, "backups", beforeUpgradePrefix+"*", "node.turso"))
		if err != nil || len(archives) != 1 {
			t.Fatalf("restore did not retain the pre-upgrade copy: %v, %v, %v", archives, retained, err)
		}
		relative, err := filepath.Rel(staging, archives[0])
		if err != nil || !slices.Contains(retained, filepath.ToSlash(relative)) || readOnlySchemaInteger(t, archives[0], legacyColumn) != 1 {
			t.Fatalf("restore did not report the pre-upgrade copy: %v, %v", retained, err)
		}
		restored := reopenSchemaFixture(t, staging, node)
		checkLegacyStoreRows(t, restored, want)
	})

	t.Run("prior binary", func(t *testing.T) {
		binary := os.Getenv("SAILRY_PRIOR_STORE_TEST_BINARY")
		if binary == "" {
			t.Skip("set SAILRY_PRIOR_STORE_TEST_BINARY to the prior Store test binary with TestLegacyStoreReader")
		}
		t.Run("upgraded", func(t *testing.T) {
			checkWithPriorStore(t, binary, profile, want)
		})
		t.Run("fresh", func(t *testing.T) {
			fresh, _, storage := schemaFixture(t)
			seedLegacyStore(t, storage)
			want := legacyStoreRows(t, storage)
			closeLegacyStore(t, storage)
			checkWithPriorStore(t, binary, fresh, want)
		})
	})
}

func closeLegacyStore(t *testing.T, storage *Store) {
	t.Helper()
	if err := storage.Close(); err != nil {
		t.Fatal(err)
	}
}

func seedLegacyStore(t *testing.T, storage *Store) {
	t.Helper()
	ctx, node := t.Context(), storage.NodeID
	projectPath := filepath.Join(storage.Profile, "project")
	if err := os.Mkdir(projectPath, 0o700); err != nil {
		t.Fatal(err)
	}
	var collection protocol.KnowledgeCollection
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		project, err := projectTaskFixtureProject(ctx, db, projectPath)
		if err != nil {
			return err
		}
		provider := protocol.DefaultConversationProvider()
		provider.ID, provider.Revision, provider.Name = protocol.NewProviderID(), 1, "Fixture"
		provider.Api, provider.Authentication = protocol.ConversationModelApiChatCompletions, protocol.AuthenticationApiKey
		provider.Endpoint, provider.Enabled, provider.DefaultModel = "http://fixture.invalid/v1", true, "fixture"
		model := protocol.DefaultConversationModel()
		model.ID, model.Context, model.Output, model.Tools = "fixture", 32000, 8000, true
		provider.Models = []protocol.ConversationModel{model}
		body, err := encode(providerConfiguration{ID: provider.ID, Provider: &provider, Listed: true})
		if err != nil {
			return err
		}
		user, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO providers(id,user,body) VALUES(?1,?2,?3)", provider.ID.String(), user.ID.String(), body); err != nil {
			return err
		}
		config := protocol.DefaultSessionConfig()
		config.Provider, config.Model = provider.ID, provider.DefaultModel
		config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionProject
		out, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Project: &project, Config: &config})
		if err != nil {
			return err
		}
		session := out.Data.(protocol.Session)
		now := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
		card, err := CreateProjectTodo(ctx, db, protocol.NewRequestID(), protocol.CreateProjectTodoInput{
			Project: project, Title: "Fixture card", Message: "Fixture input", Human: true,
		}, now.UnixMilli())
		if err != nil {
			return err
		}
		request := protocol.NewRequest(node, protocol.Command{Kind: "submit_turn", Data: &protocol.CommandSubmitTurnPayload{
			Session: session.ID, ExpectedRevision: session.Revision, Message: protocol.ConversationInput{Text: card.Message},
		}})
		encoded, err := json.Marshal(request)
		if err != nil {
			return err
		}
		if previous, err := admission.Admit(ctx, db, node, request, encoded); err != nil || previous != nil {
			return fmt.Errorf("admit fixture turn: %+v, %v", previous, err)
		}
		out, _, err = ExecuteAgentCommand(ctx, db, node, storage.Profile, node, request, now)
		if err != nil {
			return err
		}
		if err := admission.Complete(ctx, db, node, request.ID, link.Response{Output: out}); err != nil {
			return err
		}
		turn := out.Data.(protocol.QueuedTurn)
		card.Session, card.Turn, card.Worktree = &session.ID, &turn.ID, session.Worktree
		card.Mode, card.Permission = turn.Config.Mode, turn.Config.Permission
		if _, err := BindProjectTaskTurn(ctx, db, card); err != nil {
			return err
		}
		inv, _, err := ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != turn.ID {
			return fmt.Errorf("claim fixture turn: %+v, %v", inv, err)
		}
		if err := queueFixtureInput(ctx, db, session.ID, turn.ID, now); err != nil {
			return err
		}
		if _, _, err := FinishTurn(ctx, db, turn.ID, protocol.ConversationStatusCompleted, nil, now.Add(time.Second)); err != nil {
			return err
		}
		terminal := protocol.DefaultTerminalInfo()
		terminal.ID, terminal.Worktree, terminal.Revision = protocol.NewTerminalID(), &session.Worktree, 7
		terminal.Title = new("Fixture terminal")
		terminal.Status = protocol.TerminalStatus{Kind: "running"}
		if _, err := SaveTerminal(ctx, db, terminal, false); err != nil {
			return err
		}
		definition := protocol.DefaultKnowledgeDefinition()
		definition.Name = "Fixture notes"
		definition.Source = protocol.KnowledgeSource{Kind: "directory", Data: &protocol.KnowledgeSourceDirectoryPayload{Path: projectPath}}
		out, _, err = ExecuteKnowledge(ctx, db, protocol.NewRequest(node, protocol.Command{Kind: "create_knowledge_collection", Data: &protocol.CommandCreateKnowledgeCollectionPayload{Definition: definition}}))
		if err == nil {
			collection = out.Data.(protocol.KnowledgeCollection)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id := collection.ID.String()
	schemaExecute(t, storage.Knowledge, `INSERT INTO collections(id,generation,scope,rebuild) VALUES(?1,1,zeroblob(32),0)`, id)
	schemaExecute(t, storage.Knowledge, `INSERT INTO sources(id,collection,locator,revision,modified_ms,tags,embedded) VALUES(1,?1,'notes.md','1',20,'[]',0)`, id)
	schemaExecute(t, storage.Knowledge, `INSERT INTO chunks(id,key,source,ordinal,title,text,field0,field1,cjk0,cjk1,position) VALUES(1,'fixture',1,0,'','fixture','fixture','','','','{}')`)
}

func changeLegacyRequestSchema(t *testing.T, storage *Store) {
	t.Helper()
	// Model an older, divergent table with a required legacy column and
	// a changed constraint. The current reconciler must rebuild this populated
	// parent table without losing the turn's composite receipt reference.
	exclusive, err := storage.Node.Exclusive(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer exclusive.Close()
	_, err = exclusive.Connection().ExecContext(t.Context(), `
		PRAGMA foreign_keys=OFF;
		CREATE TABLE legacy_requests (
			caller BLOB NOT NULL, id TEXT NOT NULL, body BLOB NOT NULL,
			status TEXT NOT NULL, result TEXT, at INTEGER NOT NULL DEFAULT 0,
			scope BLOB, legacy_note TEXT NOT NULL,
			PRIMARY KEY(caller,id)
		);
		INSERT INTO legacy_requests SELECT caller,id,body,status,result,at,scope,'old' FROM requests;
		DROP TABLE requests;
		ALTER TABLE legacy_requests RENAME TO requests;
		PRAGMA foreign_keys=ON;
	`)
	if err != nil {
		t.Fatal(err)
	}
}

func legacyStoreRows(t *testing.T, storage *Store) map[string]string {
	t.Helper()
	ctx := t.Context()
	result := make(map[string]string)
	if err := storage.Node.Read(ctx, func(db *sql.Conn) error {
		for _, query := range []struct{ name, sql string }{
			{"project", `SELECT json_array(id,name,owner,visibility,hex(appearance)) FROM projects`},
			{"worktree", `SELECT json_array(id,project,owner,main) FROM worktrees`},
			{"provider", `SELECT json_array(id,user,shared,hex(body)) FROM providers`},
			{"session", `SELECT json_array(id,state,owner,project,worktree,revision,history_revision) FROM sessions`},
			{"permissions", `SELECT json_array(session,revision,worktree,hex(config)) FROM session_revisions`},
			{"card", `SELECT json_array(project,item,task,turn,revision,state,hex(body)) FROM project_task_cards WHERE state='submitted'`},
			{"history", `SELECT json_group_array(record_json) FROM (SELECT json_array(sequence,session,id,turn,hex(body)) AS record_json FROM agent_events ORDER BY sequence)`},
			{"run", `SELECT json_array(turn,hex(body),hex(provider),hex(input)) FROM agent_runs`},
			{"terminal", `SELECT json_array(id,owner,worktree,hex(body)) FROM terminals`},
		} {
			var value string
			if err := db.QueryRowContext(ctx, query.sql).Scan(&value); err != nil {
				return fmt.Errorf("read %s: %w", query.name, err)
			}
			result[query.name] = value
		}
		var receipt, turnID string
		var requestBody []byte
		if err := db.QueryRowContext(ctx, `
			SELECT json_array(hex(r.caller),r.id,hex(r.body),r.status,r.result,r.at,hex(r.scope),t.id,t.session,t.revision),
				r.body,t.id
			FROM requests r JOIN turns t ON t.caller=r.caller AND t.request=r.id
			WHERE r.status='completed' AND r.result IS NOT NULL
		`).Scan(&receipt, &requestBody, &turnID); err != nil {
			return err
		}
		var request protocol.Request
		if err := json.Unmarshal(requestBody, &request); err != nil {
			return err
		}
		replay, err := admission.Existing(ctx, db, storage.NodeID, request, requestBody)
		if err != nil || replay == nil || replay.Fault != nil {
			return fmt.Errorf("read original request receipt: %+v, %v", replay, err)
		}
		turn, ok := dispatchValue[protocol.QueuedTurn](replay.Output.Data)
		if !ok || replay.Output.Kind != "queued_turn" || turn.ID.String() != turnID {
			return fmt.Errorf("receipt did not resolve the original turn: %+v", replay.Output)
		}
		result["receipt"] = receipt
		var project, worktree string
		if err := db.QueryRowContext(ctx, `SELECT p.path,w.path FROM projects p JOIN worktrees w ON w.project=p.id AND w.main=1`).Scan(&project, &worktree); err != nil {
			return err
		}
		catalog, err := ReadKnowledgeCatalog(ctx, db)
		if err != nil || len(catalog) != 1 {
			return fmt.Errorf("read fixture knowledge catalog: %v, %w", catalog, err)
		}
		path := filepath.Join(storage.Profile, "project")
		source := ReadKnowledgeSource(catalog[0].Collection.Definition.Source)
		if project != path || worktree != path || source.Path != path {
			return fmt.Errorf("fixture paths did not follow profile: project %q, worktree %q, knowledge %q, want %q", project, worktree, source.Path, path)
		}
		catalog[0].Collection.Definition.Source.Data = &protocol.KnowledgeSourceDirectoryPayload{Node: source.Node, Path: "project"}
		body, err := json.Marshal(catalog[0])
		result["knowledge catalog"] = string(body)
		return errors.Join(err, auditReferences(ctx, db))
	}); err != nil {
		t.Fatal(err)
	}
	if result["history"] == "[]" {
		t.Fatal("fixture has no history")
	}
	var key string
	if err := storage.Knowledge.Read(ctx, func(db *sql.Conn) error {
		return db.QueryRowContext(ctx, `SELECT key FROM chunks WHERE fts_match(field0,field1,cjk0,cjk1,'"fixture"')`).Scan(&key)
	}); err != nil || key != "fixture" {
		t.Fatalf("fixture knowledge index: key %q, error %v", key, err)
	}
	return result
}

func checkLegacyStoreRows(t *testing.T, storage *Store, want map[string]string) {
	t.Helper()
	got := legacyStoreRows(t, storage)
	if !maps.Equal(got, want) {
		for key, value := range want {
			if got[key] != value {
				t.Errorf("%s changed: got %q, want %q", key, got[key], value)
			}
		}
	}
}

func checkWithPriorStore(t *testing.T, binary, profile string, want map[string]string) {
	t.Helper()
	expected := filepath.Join(t.TempDir(), "expected.json")
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(expected, data, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), binary, "-test.run=^TestLegacyStoreReader$", "-test.v")
	command.Env = append(os.Environ(), "SAILRY_STORE_COMPAT_PROFILE="+profile, "SAILRY_STORE_COMPAT_ROWS="+expected)
	if output, err := command.CombinedOutput(); err != nil || !strings.Contains(string(output), "--- PASS: TestLegacyStoreReader ") {
		t.Fatalf("prior Store could not read %s: %v\n%s", profile, err, output)
	}
}

// TestLegacyStoreReader is also compiled into the prior revision, so all
// storage opening and read paths in this subprocess are from that revision.
func TestLegacyStoreReader(t *testing.T) {
	profile, expected := os.Getenv("SAILRY_STORE_COMPAT_PROFILE"), os.Getenv("SAILRY_STORE_COMPAT_ROWS")
	if profile == "" || expected == "" {
		t.Skip("invoked by TestStartupLegacyDataSafety/prior binary")
	}
	body, err := os.ReadFile(expected)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.Unmarshal(body, &want); err != nil {
		t.Fatal(err)
	}
	checkLegacyStoreRows(t, reopenSchemaFixture(t, profile, protocol.NodeID{1}), want)
}
