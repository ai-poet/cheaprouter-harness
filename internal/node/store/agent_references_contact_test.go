package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/plugins"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestAgentHistoryContactBoundary(t *testing.T) {
	for _, directory := range []string{protocol.DirectoryBot, protocol.DirectoryTeam} {
		t.Run(directory, func(t *testing.T) {
			t.Parallel()
			storage, node, session, turn, _ := agentHistoryFixture(t, protocol.WorkModeCode)
			ctx := t.Context()
			source := AgentHistorySource{Caller: node, Session: session.ID, Turn: turn}
			err := storage.Node.Write(ctx, func(db *sql.Conn) error {
				bind := func(id protocol.SessionID, namespace, kind, identity, dir string) error {
					_, err := db.ExecContext(ctx, "INSERT INTO session_associations(session,namespace,kind,identity,directory) VALUES(?1,?2,?3,?4,?5)", id.String(), namespace, kind, identity, dir)
					return err
				}
				contact := protocol.RoleID{1}.String()
				if err := bind(session.ID, "test", "desk", contact, directory); err != nil {
					return err
				}
				var sessions []protocol.Session
				for _, a := range [][4]string{
					{"test", "desk", contact, directory},
					{"test", "desk", contact, directory},
					{"test", "desk", protocol.RoleID{2}.String(), directory},
					{"test", "other-desk", contact, directory},
					{"other", "desk", contact, directory},
					{"test", "desk", contact, ""},
					{},
				} {
					out, _, err := createSession(ctx, db, node, "", protocol.CommandCreateSessionPayload{Config: &session.Config})
					if err != nil {
						return err
					}
					target := out.Data.(protocol.Session)
					if a[0] != "" {
						if err = bind(target.ID, a[0], a[1], a[2], a[3]); err != nil {
							return err
						}
					}
					sessions = append(sessions, target)
				}
				list := func(args map[string]any) (page agentDirectoryPage, err error) {
					raw, err := encode(args)
					if err != nil {
						return page, err
					}
					data, err := ReadAgentReference(ctx, db, node, source, "list_sessions", raw)
					if err != nil {
						return page, err
					}
					return page, json.Unmarshal(data, &page)
				}
				page, err := list(map[string]any{"limit": 1})
				if err != nil || len(page.Sessions) != 1 || page.Sessions[0].Session != sessions[1].ID || page.NextBefore == nil {
					return fmt.Errorf("first page: %+v, %v", page, err)
				}
				if _, err := db.ExecContext(ctx, "UPDATE sessions SET history_revision=history_revision+1 WHERE id=?1", sessions[2].ID.String()); err != nil {
					return err
				}
				next, err := list(map[string]any{"revision": page.Revision, "before": *page.NextBefore})
				if err != nil || len(next.Sessions) != 1 || next.Sessions[0].Session != sessions[0].ID || next.NextBefore != nil {
					return fmt.Errorf("next page: %+v, %v", next, err)
				}
				order, err := ReadSession(ctx, db, sessions[2].ID)
				if err != nil {
					return err
				}
				if _, err := list(map[string]any{"before": order.CreationOrder}); err == nil {
					return errors.New("foreign cursor accepted")
				}
				check := func(id protocol.SessionID, allowed bool) error {
					for _, kind := range []string{"read_session", "search_session"} {
						args := map[string]any{"session": id}
						if kind == "search_session" {
							args["text"] = "fixture"
						}
						raw, err := encode(args)
						if err != nil {
							return err
						}
						_, err = ReadAgentReference(ctx, db, node, source, kind, raw)
						var f *protocol.Fault
						if (allowed && err != nil) || (!allowed && (!errors.As(err, &f) || f.Code != protocol.ErrorCodePermissionDenied)) {
							return fmt.Errorf("%s for %s, allowed=%v: %v", kind, id, allowed, err)
						}
					}
					return nil
				}
				for i, target := range sessions {
					if err := check(target.ID, i < 2); err != nil {
						return err
					}
				}
				// The user may share a specific conversation on this turn.
				input := protocol.DefaultConversationInput()
				input.Text = "Review this"
				input.References = []protocol.ConversationReference{{Label: "Shared", Target: protocol.ConversationReferenceTarget{Kind: "session", Data: sessions[2].ID}}}
				if err := validateAgentReferences(ctx, db, session, input, nil); err != nil {
					return err
				}
				raw, err := encode(input)
				if err != nil {
					return err
				}
				if _, err = db.ExecContext(ctx, "UPDATE agent_runs SET input=?1 WHERE turn=?2", raw, turn.String()); err != nil {
					return err
				}
				if err := check(sessions[2].ID, true); err != nil {
					return err
				}
				if err := check(sessions[3].ID, false); err != nil {
					return err
				}
				page, err = list(map[string]any{"include_current": true})
				if err != nil || len(page.Sessions) != 3 {
					return fmt.Errorf("directory after reference: %+v %v", page, err)
				}
				// A child inherits the parent directory, but not the parent's
				// explicit references, and can always read its own session.
				if _, err = db.ExecContext(ctx, "DELETE FROM session_associations WHERE session=?1", session.ID.String()); err != nil {
					return err
				}
				parent, err := encode(protocol.Delegation{Session: sessions[0].ID, Turn: turn, Entry: "call"})
				if err != nil {
					return err
				}
				if _, err = db.ExecContext(ctx, "INSERT INTO agent_delegations(turn,parent_turn,entry,part,body) VALUES(?1,?1,'call',0,?2)", turn.String(), parent); err != nil {
					return err
				}
				if err := check(session.ID, true); err != nil {
					return err
				}
				if err := check(sessions[0].ID, true); err != nil {
					return err
				}
				if err := check(sessions[2].ID, false); err != nil {
					return err
				}
				page, err = list(map[string]any{"include_current": true})
				if err != nil || len(page.Sessions) != 3 {
					return fmt.Errorf("worker directory: %+v %v", page, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAgentHistoryContactBoundaryInputProvenance(t *testing.T) {
	t.Parallel()
	storage, node, foreign, foreignTurn, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	const (
		secretText  = "FOREIGN_CONTACT_SECRET_MARKER"
		secretTitle = "Foreign Contact Secret Title"
	)
	err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		local, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		ctx := WithUser(ctx, local)
		defaultsBody, err := encode(foreign.Config)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO defaults(singleton,revision,config) VALUES(1,1,?1)", defaultsBody); err != nil {
			return err
		}
		makeBot := func(key, name string) (protocol.RoleProfile, error) {
			role := protocol.DefaultRoleProfile()
			role.ID, role.Key, role.Name = protocol.NewRoleID(), key, name
			role.Model = &protocol.RoleModel{Provider: foreign.Config.Provider, Model: foreign.Config.Model}
			return putRole(ctx, db, role, 0)
		}
		botA, err := makeBot("contact-bot-a", "Contact Bot A")
		if err != nil {
			return err
		}
		botB, err := makeBot("contact-bot-b", "Contact Bot B")
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO session_associations(session,namespace,kind,identity,directory) VALUES(?1,?2,'bot',?3,?4)",
			foreign.ID.String(), protocol.DirectoryNamespace, botB.ID.String(), protocol.DirectoryBot); err != nil {
			return err
		}
		record := canonical.NewRecord(foreignTurn, "message", ptr(canonical.NewMessage(canonical.User, canonical.Text(0, secretText))), now)
		record.Provenance.Author = "user"
		if _, _, err := AppendCanonical(ctx, db, foreign.ID, record); err != nil {
			return err
		}
		if _, _, err := FinishTurn(ctx, db, foreignTurn, protocol.ConversationStatusCompleted, nil, now); err != nil {
			return err
		}
		foreignCurrent, err := ReadSession(ctx, db, foreign.ID)
		if err != nil {
			return err
		}
		renamedOut, _, err := renameSession(ctx, db, protocol.CommandRenameSessionPayload{Session: foreign.ID, ExpectedRevision: foreignCurrent.Revision, Title: secretTitle})
		if err != nil {
			return err
		}
		foreign = renamedOut.Data.(protocol.Session)

		sameOut, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Association: protocol.NewBotDiscussion(botA.ID), ReuseExisting: false})
		if err != nil {
			return err
		}
		sameContact := sameOut.Data.(protocol.Session)
		sourceOut, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Association: protocol.NewBotDiscussion(botA.ID), ReuseExisting: false})
		if err != nil {
			return err
		}
		sourceSession := sourceOut.Data.(protocol.Session)

		info := pluginTestInfo("contact-continuation-fixture", 'c')
		extension := protocol.DefaultPluginExtension()
		extension.ApiVersion = "v1"
		extension.Actions = []protocol.PluginAction{protocol.PluginActionControlConversation}
		extension.ContinuationMarker = &protocol.PluginDesktopNavigation{Label: "Continue work"}
		info.Extension = &extension
		info, err = InstallPlugin(ctx, db, info, 0, true)
		if err != nil {
			return err
		}
		scope := protocol.DefaultPluginContext()
		scope.Package, scope.Session, scope.Worktree = plugins.PackageReference(info), &sourceSession.ID, &sourceSession.Worktree
		stateValue, err := WritePluginValue(ctx, db, scope.Package, "run/state", json.RawMessage(`{"active":true}`), 0, nil)
		if err != nil {
			return err
		}

		sharedInput := func(text string) protocol.ConversationInput {
			msg := protocol.DefaultConversationInput()
			msg.Text = text
			msg.References = []protocol.ConversationReference{{
				Label:  "Cross-contact conversation",
				Target: protocol.ConversationReferenceTarget{Kind: "session", Data: foreign.ID},
			}}
			return msg
		}
		admitLedger := func(req protocol.Request) error {
			raw, err := encode(req)
			if err != nil {
				return err
			}
			_, err = db.ExecContext(ctx, "INSERT INTO requests(caller,id,body,status) VALUES(?1,?2,?3,'admitted')", node[:], req.ID.String(), raw)
			return err
		}
		assertNoLeak := func(err error) error {
			if err == nil {
				return nil
			}
			encoded, _ := json.Marshal(err)
			combined := err.Error() + " " + string(encoded)
			if strings.Contains(combined, secretText) || strings.Contains(combined, secretTitle) {
				return fmt.Errorf("error leaked foreign session content: %s", combined)
			}
			return nil
		}
		verifyTurn := func(label string, turn protocol.TurnID, wantForeignAllowed bool) error {
			source := AgentHistorySource{Caller: node, Session: sourceSession.ID, Turn: turn}
			// Same-contact history is always readable and searchable.
			for _, kind := range []string{"read_session", "search_session"} {
				args := map[string]any{"session": sameContact.ID}
				if kind == "search_session" {
					args["text"] = "fixture"
				}
				raw, err := encode(args)
				if err != nil {
					return err
				}
				if _, err := ReadAgentReference(ctx, db, node, source, kind, raw); err != nil {
					return fmt.Errorf("%s: same-contact %s failed: %w", label, kind, err)
				}
			}
			// Directory listing and cursor boundary remain strictly contact-scoped.
			listRaw, err := encode(map[string]any{"include_current": true})
			if err != nil {
				return err
			}
			listData, err := ReadAgentReference(ctx, db, node, source, "list_sessions", listRaw)
			if err != nil {
				return fmt.Errorf("%s: list_sessions failed: %w", label, err)
			}
			var page agentDirectoryPage
			if err := json.Unmarshal(listData, &page); err != nil {
				return err
			}
			if len(page.Sessions) != 2 {
				return fmt.Errorf("%s: directory sessions = %+v, want 2 same-contact sessions", label, page.Sessions)
			}
			for _, entry := range page.Sessions {
				if entry.Session == foreign.ID {
					return fmt.Errorf("%s: foreign session appeared in directory listing", label)
				}
			}
			cursorRaw, err := encode(map[string]any{"before": foreign.CreationOrder})
			if err != nil {
				return err
			}
			_, cursorErr := ReadAgentReference(ctx, db, node, source, "list_sessions", cursorRaw)
			var cursorFault *protocol.Fault
			if !errors.As(cursorErr, &cursorFault) || cursorFault.Code != protocol.ErrorCodePermissionDenied {
				return fmt.Errorf("%s: foreign cursor error = %v, want PermissionDenied", label, cursorErr)
			}
			if err := assertNoLeak(cursorErr); err != nil {
				return err
			}

			// Cross-contact session exception applies only to trusted user input.
			for _, kind := range []string{"read_session", "search_session"} {
				args := map[string]any{"session": foreign.ID}
				if kind == "search_session" {
					args["text"] = secretText
				}
				raw, err := encode(args)
				if err != nil {
					return err
				}
				data, err := ReadAgentReference(ctx, db, node, source, kind, raw)
				if wantForeignAllowed {
					if err != nil {
						return fmt.Errorf("%s: trusted %s rejected: %w", label, kind, err)
					}
					if !strings.Contains(string(data), secretText) {
						return fmt.Errorf("%s: trusted %s did not return target history: %s", label, kind, data)
					}
					continue
				}
				var denied *protocol.Fault
				if !errors.As(err, &denied) || denied.Code != protocol.ErrorCodePermissionDenied {
					return fmt.Errorf("%s: untrusted %s = %v (data=%s), want PermissionDenied", label, kind, err, data)
				}
				if err := assertNoLeak(err); err != nil {
					return err
				}
			}
			return nil
		}

		settleTurn := func(turn protocol.TurnID) error {
			if err := queueFixtureInput(ctx, db, sourceSession.ID, turn, now); err != nil {
				return err
			}
			_, _, err := FinishTurn(ctx, db, turn, protocol.ConversationStatusCompleted, nil, now)
			return err
		}

		// 1. Ordinary user submit_turn with explicit cross-contact session reference: allowed.
		current, err := ReadSession(ctx, db, sourceSession.ID)
		if err != nil {
			return err
		}
		submitReq := protocol.NewRequest(node, protocol.Command{
			Kind: "submit_turn",
			Data: &protocol.CommandSubmitTurnPayload{Session: sourceSession.ID, ExpectedRevision: current.Revision, Message: sharedInput("User shared session")},
		})
		if err := admitLedger(submitReq); err != nil {
			return err
		}
		submitOut, _, err := ExecuteAgentCommand(ctx, db, node, storage.Profile, node, submitReq, now)
		if err != nil {
			return err
		}
		userTurn := submitOut.Data.(protocol.QueuedTurn).ID
		inv, _, err := ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != userTurn {
			return fmt.Errorf("user turn was not claimed: %v", err)
		}
		if err := verifyTurn("ordinary user submit_turn", userTurn, true); err != nil {
			return err
		}
		if err := settleTurn(userTurn); err != nil {
			return err
		}

		// 2. Automatic plugin continue_turn (User == false) carrying cross-contact reference: denied.
		autoInput := protocol.CommandContinueTurnPayload{
			Session: sourceSession.ID, After: &userTurn, Message: sharedInput("Automatic plugin continuation"),
			Key: "run/state", ExpectedRevision: stateValue.Revision, Scope: protocol.PluginStorageScopeNode, User: false,
		}
		autoReq := protocol.NewRequest(node, protocol.Command{Kind: "continue_turn", Data: &autoInput})
		autoReq.Plugin = &scope
		if err := admitLedger(autoReq); err != nil {
			return err
		}
		autoOut, _, err := ExecuteBackgroundCommand(ctx, db, node, node, autoReq, now)
		if err != nil {
			return err
		}
		autoTurn := autoOut.Data.(protocol.QueuedTurn).ID
		inv, _, err = ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != autoTurn || inv.Run.Continuation == nil || inv.Run.Continuation.User {
			return fmt.Errorf("automatic continuation was not claimed with User=false: %+v %v", inv, err)
		}
		if err := verifyTurn("automatic continue_turn (User=false)", autoTurn, false); err != nil {
			return err
		}
		if err := settleTurn(autoTurn); err != nil {
			return err
		}

		// 3. Plugin transaction continue operation (always automatic, User == false): denied.
		txReq := protocol.NewRequest(node, protocol.Command{
			Kind: "plugin_transaction",
			Data: &protocol.CommandPluginTransactionPayload{Operations: []protocol.PluginTransactionOperation{{
				Kind: "continue",
				Data: protocol.PluginTransactionOperationContinuePayload{
					Session: sourceSession.ID, After: &autoTurn, Message: sharedInput("Transaction automatic continuation"),
					Key: "run/state", ExpectedRevision: stateValue.Revision, Scope: protocol.PluginStorageScopeNode,
				},
			}}},
		})
		txReq.Plugin = &scope
		if err := admitLedger(txReq); err != nil {
			return err
		}
		txOut, _, err := ExecutePluginStorageCommand(ctx, db, node, storage.Profile, node, txReq)
		if err != nil {
			return err
		}
		txResults := txOut.Data.([]protocol.Output)
		txTurn := txResults[0].Data.(protocol.QueuedTurn).ID
		inv, _, err = ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != txTurn || inv.Run.Continuation == nil || inv.Run.Continuation.User {
			return fmt.Errorf("transaction continuation was not claimed: %+v %v", inv, err)
		}
		if err := verifyTurn("plugin_transaction continue", txTurn, false); err != nil {
			return err
		}
		if err := settleTurn(txTurn); err != nil {
			return err
		}

		// 4. User-initiated plugin continue_turn (User == true) carrying cross-contact reference: allowed.
		userContInput := protocol.CommandContinueTurnPayload{
			Session: sourceSession.ID, After: &txTurn, Message: sharedInput("User-initiated plugin continuation"),
			Key: "run/state", ExpectedRevision: stateValue.Revision, Scope: protocol.PluginStorageScopeNode, User: true,
		}
		userContReq := protocol.NewRequest(node, protocol.Command{Kind: "continue_turn", Data: &userContInput})
		userContReq.Plugin = &scope
		if err := admitLedger(userContReq); err != nil {
			return err
		}
		userContOut, _, err := ExecuteBackgroundCommand(ctx, db, node, node, userContReq, now)
		if err != nil {
			return err
		}
		userContTurn := userContOut.Data.(protocol.QueuedTurn).ID
		inv, _, err = ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != userContTurn || inv.Run.Continuation == nil || !inv.Run.Continuation.User {
			return fmt.Errorf("user continuation was not claimed with User=true: %+v %v", inv, err)
		}
		if err := verifyTurn("user continue_turn (User=true)", userContTurn, true); err != nil {
			return err
		}
		if err := settleTurn(userContTurn); err != nil {
			return err
		}

		// 5. Module-generated directory turn (QueueModuleTurn, run.Module != ""): denied.
		moduleQueued, _, err := QueueModuleTurn(ctx, db, node, storage.Profile, "calendar", protocol.NewOrderedRequestID(), botA.ID, sharedInput("Module wake"))
		if err != nil {
			return err
		}
		if moduleQueued.Session != sourceSession.ID {
			return fmt.Errorf("QueueModuleTurn chose session %s, want %s", moduleQueued.Session, sourceSession.ID)
		}
		inv, _, err = ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != moduleQueued.ID || inv.Run.Module != "calendar" {
			return fmt.Errorf("module turn was not claimed: %+v %v", inv, err)
		}
		if err := verifyTurn("QueueModuleTurn", moduleQueued.ID, false); err != nil {
			return err
		}
		if err := settleTurn(moduleQueued.ID); err != nil {
			return err
		}

		// 6. Module-originated session turn (queueSessionModuleTurn, run.TurnOrigin != nil) and notice turn (run.Notice): denied.
		originTurn, _, err := queueSessionModuleTurn(ctx, db, node, "scheduler", sourceSession.ID, sharedInput("Scheduled module turn"), protocol.TurnOrigin{Label: "Schedule"}, "sched-1", true, now)
		if err != nil {
			return err
		}
		inv, _, err = ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != originTurn || inv.Run.TurnOrigin == nil {
			return fmt.Errorf("turn-origin module turn was not claimed: %+v %v", inv, err)
		}
		if err := verifyTurn("queueSessionModuleTurn (TurnOrigin)", originTurn, false); err != nil {
			return err
		}
		// Flip the active run to a system notice without TurnOrigin to verify Notice exclusion independently.
		noticeRun := inv.Run
		noticeRun.TurnOrigin = nil
		noticeRun.Notice = true
		if err := putAgentRun(ctx, db, noticeRun); err != nil {
			return err
		}
		if err := verifyTurn("background notice run", originTurn, false); err != nil {
			return err
		}
		if err := settleTurn(originTurn); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
