package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/admission"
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
				// Replacing the input alone, the old boolean record and a
				// malformed set must all fail closed.
				if err := check(sessions[2].ID, false); err != nil {
					return err
				}
				for _, body := range []string{"1", fmt.Sprintf(`[%q, "invalid"]`, sessions[2].ID)} {
					if _, err = db.ExecContext(ctx, "INSERT OR REPLACE INTO agent_state(owner,key,body) VALUES('node',?1,?2)", historyInputKey(turn), body); err != nil {
						return err
					}
					if err := check(sessions[2].ID, false); err != nil {
						return err
					}
				}
				trusted, err := encode([]protocol.SessionID{sessions[2].ID, sessions[3].ID})
				if err != nil {
					return err
				}
				if _, err = db.ExecContext(ctx, "UPDATE agent_state SET body=?2 WHERE owner='node' AND key=?1", historyInputKey(turn), trusted); err != nil {
					return err
				}
				if err := check(sessions[2].ID, true); err != nil {
					return err
				}
				// A trusted target must not override a non-user speaker.
				run, err := ReadAgentRun(ctx, db, turn)
				if err != nil {
					return err
				}
				bot := run
				bot.InputSpeaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerBot, ID: contact}
				if err := putAgentRun(ctx, db, bot); err != nil {
					return err
				}
				if err := check(sessions[2].ID, false); err != nil {
					return err
				}
				if err := putAgentRun(ctx, db, run); err != nil {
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
		local, err := CallerUser(ctx, db, node, node)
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
		execute := func(caller protocol.NodeID, req protocol.Request) (protocol.Output, error) {
			var out protocol.Output
			user, err := CallerUser(ctx, db, node, caller)
			if err != nil {
				return out, err
			}
			ctx := WithUser(ctx, user)
			raw, err := encode(req)
			if err != nil {
				return out, err
			}
			if req.Plugin != nil {
				if _, err = AuthorizePluginRequest(ctx, db, node, caller, req, nil); err != nil {
					return out, err
				}
			}
			if prior, err := admission.Admit(ctx, db, caller, req, raw); err != nil || prior != nil {
				return out, fmt.Errorf("admit %s: prior=%v error=%v", req.Command.Kind, prior, err)
			}
			switch req.Command.Kind {
			case "continue_turn":
				out, _, err = ExecuteBackgroundCommand(ctx, db, node, caller, req, now)
			case "plugin_transaction":
				out, _, err = ExecutePluginStorageCommand(ctx, db, node, storage.Profile, caller, req)
			default:
				out, _, err = ExecuteAgentCommand(ctx, db, node, storage.Profile, caller, req, now)
			}
			if err != nil {
				return out, err
			}
			return out, admission.Complete(ctx, db, caller, req.ID, link.Response{Output: out})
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
			var marked bool
			if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agent_state WHERE owner='node' AND key=?1)", historyInputKey(turn)).Scan(&marked); err != nil {
				return err
			}
			if marked != wantForeignAllowed {
				return fmt.Errorf("%s: direct input marker = %t, want %t", label, marked, wantForeignAllowed)
			}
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
		submitOut, err := execute(node, submitReq)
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
		autoOut, err := execute(node, autoReq)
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

		// 3. Plugin transaction continue operation (User == false): denied.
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
		txOut, err := execute(node, txReq)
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

		// 4. Plugin-declared User=true changes chaining, not access to another contact.
		userContInput := protocol.CommandContinueTurnPayload{
			Session: sourceSession.ID, After: &txTurn, Message: sharedInput("User-initiated plugin continuation"),
			Key: "run/state", ExpectedRevision: stateValue.Revision, Scope: protocol.PluginStorageScopeNode, User: true,
		}
		userContReq := protocol.NewRequest(node, protocol.Command{Kind: "continue_turn", Data: &userContInput})
		userContReq.Plugin = &scope
		userContOut, err := execute(node, userContReq)
		if err != nil {
			return err
		}
		userContTurn := userContOut.Data.(protocol.QueuedTurn).ID
		inv, _, err = ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != userContTurn || inv.Run.Continuation == nil || !inv.Run.Continuation.User {
			return fmt.Errorf("user continuation was not claimed with User=true: %+v %v", inv, err)
		}
		if err := verifyTurn("plugin continue_turn (User=true)", userContTurn, false); err != nil {
			return err
		}
		if err := settleTurn(userContTurn); err != nil {
			return err
		}

		// Starting a queued turn must not change its trusted targets.
		otherOut, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Config: &foreign.Config})
		if err != nil {
			return err
		}
		other := otherOut.Data.(protocol.Session)
		for _, tc := range []struct {
			label, kind string
			plugin      *protocol.PluginContext
			edit        string
			allowed     bool
		}{
			{"transaction continue User=true", "continue", &scope, "", false},
			{"transaction submit", "submit", &scope, "", false},
			{"plugin submit", "submit_turn", &scope, "", false},
			{"plugin queue", "queue_turn", &scope, "", false},
			{"user queue", "queue_turn", nil, "", true},
			{"plugin edits user queue", "queue_turn", nil, "plugin", false},
			{"remote caller edits user queue", "queue_turn", nil, "remote", false},
			{"user edits plugin queue", "queue_turn", &scope, "user", false},
			{"user edits user queue", "queue_turn", nil, "user", true},
			{"user adds another target to plugin queue", "queue_turn", &scope, "add", true},
		} {
			current, err := ReadSession(ctx, db, sourceSession.ID)
			if err != nil {
				return err
			}
			msg := sharedInput(tc.label)
			if tc.edit == "add" {
				msg.References[0].Target.Data = other.ID
			}
			cmd := protocol.Command{Kind: tc.kind}
			switch tc.kind {
			case "continue", "submit":
				op := protocol.PluginTransactionOperation{Kind: tc.kind}
				if tc.kind == "continue" {
					op.Data = protocol.PluginTransactionOperationContinuePayload{Session: current.ID, After: &userContTurn, Message: msg,
						Key: "run/state", ExpectedRevision: stateValue.Revision, Scope: protocol.PluginStorageScopeNode, User: true}
				} else {
					op.Data = protocol.PluginTransactionOperationSubmitPayload{Session: current.ID, ExpectedRevision: current.Revision, Message: msg}
				}
				cmd = protocol.Command{Kind: "plugin_transaction", Data: &protocol.CommandPluginTransactionPayload{Operations: []protocol.PluginTransactionOperation{op}}}
			case "submit_turn":
				cmd.Data = &protocol.CommandSubmitTurnPayload{Session: current.ID, ExpectedRevision: current.Revision, Message: msg}
			case "queue_turn":
				cmd.Data = &protocol.CommandQueueTurnPayload{Session: current.ID, ExpectedRevision: current.Revision, Message: msg}
			}
			req := protocol.NewRequest(node, cmd)
			req.Plugin = tc.plugin
			out, err := execute(node, req)
			if err != nil {
				return fmt.Errorf("%s: %w", tc.label, err)
			}
			if cmd.Kind == "plugin_transaction" {
				out = out.Data.([]protocol.Output)[0]
			}
			turn := out.Data.(protocol.QueuedTurn).ID
			if tc.edit != "" {
				msg.Text += " edited"
				if tc.edit == "add" {
					msg.References = append(msg.References, sharedInput("").References...)
				}
				edit := protocol.NewRequest(node, protocol.Command{Kind: "edit_queued_turn", Data: &protocol.CommandEditQueuedTurnPayload{
					Turn: turn, ExpectedRevision: 1, Message: msg,
				}})
				caller := node
				switch tc.edit {
				case "plugin":
					edit.Plugin = &scope
				case "remote":
					caller[1] ^= 1
					if err := SetLinkTrust(ctx, db, caller, true); err != nil {
						return err
					}
				}
				if _, err = execute(caller, edit); err != nil {
					return fmt.Errorf("%s edit: %w", tc.label, err)
				}
			}
			if tc.kind == "queue_turn" {
				start := protocol.NewRequest(node, protocol.Command{Kind: "start_queued_turn", Data: &protocol.CommandStartQueuedTurnPayload{Turn: turn}})
				if _, err = execute(node, start); err != nil {
					return fmt.Errorf("%s start: %w", tc.label, err)
				}
			}
			inv, _, err := ClaimNext(ctx, db, now)
			if err != nil || inv == nil || inv.Run.Turn != turn || inv.Message.Text != msg.Text {
				return fmt.Errorf("%s: final input was not claimed: %v", tc.label, err)
			}
			if tc.kind == "continue" && (inv.Run.Continuation == nil || !inv.Run.Continuation.User) {
				return errors.New("transaction did not retain User=true")
			}
			if err := verifyTurn(tc.label, turn, tc.allowed); err != nil {
				return err
			}
			if tc.edit == "add" {
				args, _ := encode(map[string]any{"session": other.ID})
				_, err := ReadAgentReference(ctx, db, node, AgentHistorySource{Caller: node, Session: current.ID, Turn: turn}, "read_session", args)
				if !providerFixtureFault(err, protocol.ErrorCodePermissionDenied) {
					return fmt.Errorf("new target promoted inherited plugin reference: %v", err)
				}
			}
			if tc.edit == "user" {
				if err := queueFixtureInput(ctx, db, current.ID, turn, now); err != nil {
					return err
				}
				if _, _, err = FinishTurn(ctx, db, turn, protocol.ConversationStatusFailed, nil, now); err != nil {
					return err
				}
				for _, kind := range []string{"submit_turn", "replace_turn"} {
					cmd := protocol.Command{Kind: kind, Data: &protocol.CommandSubmitTurnPayload{Session: current.ID, ExpectedRevision: current.Revision, RetryOf: &turn, Message: msg}}
					if kind == "replace_turn" {
						revision, err := historyRevision(ctx, db, current.ID)
						if err != nil {
							return err
						}
						msg.Text += " replaced"
						cmd.Data = &protocol.CommandReplaceTurnPayload{Session: current.ID, ExpectedRevision: current.Revision, ExpectedHistoryRevision: revision, ExpectedHead: turn, Turn: turn, Message: msg}
					}
					out, err := execute(node, protocol.NewRequest(node, cmd))
					if err != nil {
						return fmt.Errorf("%s %s: %w", tc.label, kind, err)
					}
					if kind == "replace_turn" {
						turn = out.Data.(protocol.OutputTurnReplacedPayload).Turn.ID
					} else {
						turn = out.Data.(protocol.QueuedTurn).ID
					}
					inv, _, err := ClaimNext(ctx, db, now)
					if err != nil || inv == nil || inv.Run.Turn != turn {
						return fmt.Errorf("%s claim: %v", kind, err)
					}
					if err := verifyTurn(tc.label+" "+kind, turn, tc.allowed); err != nil {
						return err
					}
					if err := settleTurn(turn); err != nil {
						return err
					}
				}
				continue
			}
			if err := settleTurn(turn); err != nil {
				return err
			}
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
		// Queue and session removal reclaim Node-private authority.
		current, err = ReadSession(ctx, db, sourceSession.ID)
		if err != nil {
			return err
		}
		queued, err := execute(node, protocol.NewRequest(node, protocol.Command{Kind: "queue_turn", Data: &protocol.CommandQueueTurnPayload{Session: current.ID, ExpectedRevision: current.Revision, Message: sharedInput("remove")}}))
		if err != nil {
			return err
		}
		removed := queued.Data.(protocol.QueuedTurn).ID
		if _, err = execute(node, protocol.NewRequest(node, protocol.Command{Kind: "remove_queued_turn", Data: &protocol.CommandRemoveQueuedTurnPayload{Turn: removed, ExpectedRevision: 1}})); err != nil {
			return err
		}
		if targets, err := trustedHistoryTargets(ctx, db, removed); err != nil || len(targets) != 0 {
			return fmt.Errorf("removed queue item retained targets: %v, %v", targets, err)
		}
		if _, _, err = removeSessionTrees(ctx, db, []protocol.SessionID{current.ID}, now); err != nil {
			return err
		}
		if targets, err := trustedHistoryTargets(ctx, db, userTurn); err != nil || len(targets) != 0 {
			return fmt.Errorf("removed session retained targets: %v, %v", targets, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTrustedHistoryInputsFollowLiveForks(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		replaceSource, replaceFork bool
	}{
		{"replace source then remove fork", true, false},
		{"remove source then remove fork", false, false},
		{"remove source then replace in fork", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			storage, node, target, first, now := agentHistoryFixture(t, protocol.WorkModeCode)
			ctx := t.Context()
			if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
				local, err := CallerUser(ctx, db, node, node)
				if err != nil {
					return err
				}
				ctx := WithUser(ctx, local)
				if err = queueFixtureInput(ctx, db, target.ID, first, now); err != nil {
					return err
				}
				if _, _, err = FinishTurn(ctx, db, first, protocol.ConversationStatusCompleted, nil, now); err != nil {
					return err
				}
				out, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Config: &target.Config})
				if err != nil {
					return err
				}
				source := out.Data.(protocol.Session)
				message := protocol.ConversationInput{Text: "Fixture input", References: []protocol.ConversationReference{{
					Label: "Target", Target: protocol.ConversationReferenceTarget{Kind: "session", Data: target.ID},
				}}}
				out, err = queueFixtureCommand(ctx, db, storage, node, "submit_turn", &protocol.CommandSubmitTurnPayload{
					Session: source.ID, ExpectedRevision: source.Revision, Message: message,
				}, now)
				if err != nil {
					return err
				}
				turn := out.Data.(protocol.QueuedTurn).ID
				if inv, _, err := ClaimNext(ctx, db, now); err != nil || inv == nil || inv.Run.Turn != turn {
					return fmt.Errorf("trusted turn was not claimed: %v", err)
				}
				if err = queueFixtureInput(ctx, db, source.ID, turn, now); err != nil {
					return err
				}
				if _, _, err = FinishTurn(ctx, db, turn, protocol.ConversationStatusCompleted, nil, now); err != nil {
					return err
				}
				fork, _, err := forkConversation(ctx, db, protocol.CommandForkConversationPayload{
					Session: source.ID, Through: turn, ExpectedRevision: source.Revision,
				})
				if err != nil {
					return err
				}
				var replacement protocol.TurnID
				change := func(session protocol.Session, replace bool) error {
					if !replace {
						_, _, err := removeSession(ctx, db, session.ID, session.Revision)
						return err
					}
					revision, err := historyRevision(ctx, db, session.ID)
					if err != nil {
						return err
					}
					message.Text = "Edited input"
					out, err := queueFixtureCommand(ctx, db, storage, node, "replace_turn", &protocol.CommandReplaceTurnPayload{
						Session: session.ID, Turn: turn, ExpectedHead: turn, ExpectedHistoryRevision: revision,
						ExpectedRevision: session.Revision, Message: message,
					}, now)
					if err != nil {
						return err
					}
					replacement = out.Data.(protocol.OutputTurnReplacedPayload).Turn.ID
					return nil
				}
				check := func(id protocol.TurnID) error {
					targets, err := trustedHistoryTargets(ctx, db, id)
					if err != nil || len(targets) != 1 || targets[0] != target.ID {
						return fmt.Errorf("lost trusted targets for %s: %v %v", id, targets, err)
					}
					return nil
				}
				if err = change(source, tc.replaceSource); err != nil {
					return err
				}
				if err = check(turn); err != nil {
					return err
				}
				if err = change(fork, tc.replaceFork); err != nil {
					return err
				}
				var present bool
				if err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agent_state WHERE owner='node' AND key=?1)", historyInputKey(turn)).Scan(&present); err != nil {
					return err
				}
				if present {
					return errors.New("unreachable turn retained a trusted input marker")
				}
				if replacement != (protocol.TurnID{}) {
					return check(replacement)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
