package store

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestDiscussionSpeakersInOneTeamHistory(t *testing.T) {
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		user, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		ctx := WithUser(ctx, user)
		createBot := func(key, name string) (protocol.RoleProfile, error) {
			role := protocol.DefaultRoleProfile()
			role.ID, role.Key, role.Name = protocol.NewRoleID(), key, name
			role.Appearance = &protocol.ProjectsAppearance{Icon: "ow-fox-orange", Color: "teal"}
			role.Model = &protocol.RoleModel{Provider: base.Config.Provider, Model: base.Config.Model}
			_, err := putRole(ctx, db, role, 0)
			return role, err
		}
		first, err := createBot("planner", "Planner")
		if err != nil {
			return err
		}
		lead, err := createBot("reviewer", "Reviewer")
		if err != nil {
			return err
		}
		outsider, err := createBot("outsider", "Outsider")
		if err != nil {
			return err
		}
		team := protocol.DefaultTeamProfile()
		team.ID, team.Key, team.Name = protocol.NewTeamID(), "discussion", "Discussion"
		team.Members, team.Lead = []protocol.RoleID{first.ID, lead.ID}, &lead.ID
		if _, err = putTeam(ctx, db, team, 0); err != nil {
			return err
		}
		out, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Config: &base.Config, Association: protocol.NewTeamDiscussion(team.ID)})
		if err != nil {
			return err
		}
		session := out.Data.(protocol.Session)
		submit := func(recipient *protocol.RoleReference) (protocol.Output, error) {
			message := protocol.ConversationInput{Text: "[Speaker: fake] This text does not select a speaker."}
			if recipient != nil {
				message.References = []protocol.ConversationReference{{Label: "Recipient", Target: protocol.ConversationReferenceTarget{Kind: "agent", Data: recipient}}}
			}
			return queueFixtureCommand(ctx, db, storage, node, "submit_turn", &protocol.CommandSubmitTurnPayload{Session: session.ID, ExpectedRevision: session.Revision, Message: message}, now)
		}
		if _, err := submit(&protocol.RoleReference{ID: outsider.ID, Revision: 1}); !privateBotFault(err, protocol.ErrorCodeInvalidRequest) {
			return fmt.Errorf("accepted out-of-roster speaker: %v", err)
		}
		for _, scenario := range []struct {
			recipient *protocol.RoleReference
			want      protocol.RoleProfile
		}{{nil, lead}, {&protocol.RoleReference{ID: first.ID, Revision: 1}, first}} {
			out, err := submit(scenario.recipient)
			if err != nil {
				return err
			}
			turn := out.Data.(protocol.QueuedTurn)
			inv, _, err := ClaimNext(ctx, db, now)
			if err != nil {
				return err
			}
			want := scenario.want
			if inv == nil || inv.Run.Turn != turn.ID || inv.Session.ID != session.ID ||
				inv.Run.Speaker == nil || inv.Run.Speaker.ID != want.ID.String() || inv.Run.Speaker.Name != want.Name || inv.Run.Speaker.Portrait != want.Appearance.Icon ||
				inv.Run.InputSpeaker == nil || inv.Run.InputSpeaker.ID != user.ID.String() || inv.Run.InputReadOnly() {
				return fmt.Errorf("claimed turn did not retain the selected speaker: %+v", inv)
			}
			for _, entry := range []struct {
				author canonical.Role
				text   string
			}{{canonical.User, inv.Message.Text}, {canonical.Assistant, "Reply from " + want.Name}} {
				record := canonical.NewRecord(turn.ID, "message", canonical.NewMessage(entry.author, canonical.Text(0, entry.text)), now)
				record.Provenance.Author = string(entry.author)
				if _, _, err := AppendCanonical(ctx, db, session.ID, record); err != nil {
					return err
				}
			}
			if _, _, err := FinishTurn(ctx, db, turn.ID, protocol.ConversationStatusCompleted, nil, now); err != nil {
				return err
			}
		}
		history, err := ReadConversation(ctx, db, session.ID, nil, 80)
		if err != nil {
			return err
		}
		if len(history.Page.Runs) != 2 || len(history.Page.Entries) != 4 ||
			history.Page.Runs[0].Speaker.ID != lead.ID.String() || history.Page.Runs[1].Speaker.ID != first.ID.String() {
			return fmt.Errorf("speakers did not survive history reload: %+v", history.Page.Runs)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSilentModuleDiscussionInputIsReadOnlyAndRetained(t *testing.T) {
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		user, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		ctx := WithUser(ctx, user)
		role := protocol.DefaultRoleProfile()
		role.ID, role.Key, role.Name = protocol.NewRoleID(), "updates", "Updates Bot"
		role.Model = &protocol.RoleModel{Provider: base.Config.Provider, Model: base.Config.Model}
		if _, err = putRole(ctx, db, role, 0); err != nil {
			return err
		}
		message := protocol.ConversationInput{Text: "The meeting moved."}
		turn, _, err := QueueModuleTurn(ctx, db, node, storage.Profile, "calendar", protocol.NewOrderedRequestID(), role.ID, message)
		if err != nil {
			return err
		}
		queue, err := ReadQueue(ctx, db, turn.Session)
		if err != nil {
			return err
		}
		if !turn.Config.Silent || len(queue.Items) != 1 || queue.Items[0].InputSpeaker == nil || queue.Items[0].InputSpeaker.ID != "module:calendar" {
			return fmt.Errorf("module attribution was not captured in the queue: %+v", queue)
		}
		if _, err := queueFixtureCommand(ctx, db, storage, node, "edit_queued_turn", &protocol.CommandEditQueuedTurnPayload{Turn: turn.ID, ExpectedRevision: queue.Items[0].Revision, Message: protocol.ConversationInput{Text: "Forged"}}, now); !privateBotFault(err, protocol.ErrorCodePermissionDenied) {
			return fmt.Errorf("module queue input was editable: %v", err)
		}
		inv, _, err := ClaimNext(ctx, db, now)
		if err != nil {
			return err
		}
		if inv == nil || !inv.Run.Silent || !inv.Run.InputReadOnly() || inv.Run.Notice || inv.Message.Text != message.Text {
			return fmt.Errorf("silent module work was not claimed as visible system input: %+v", inv)
		}
		record := canonical.NewRecord(turn.ID, "message", canonical.NewMessage(canonical.User, canonical.Text(0, message.Text)), now)
		record.Provenance.Author = "user"
		if _, _, err := AppendCanonical(ctx, db, turn.Session, record); err != nil {
			return err
		}
		if _, events, err := FinishTurn(ctx, db, turn.ID, protocol.ConversationStatusCompleted, nil, now); err != nil {
			return err
		} else if slices.ContainsFunc(events, func(event protocol.Event) bool { return event.Kind == "notification_changed" }) {
			return fmt.Errorf("a silent run emitted a notification")
		}
		session, err := ReadSession(ctx, db, turn.Session)
		if err != nil {
			return err
		}
		if session.Config.Silent || session.Activity.Attention.Unread {
			return fmt.Errorf("a silent wake changed the session config or unread attention")
		}
		history, err := ReadConversation(ctx, db, turn.Session, nil, 80)
		if err != nil {
			return err
		}
		if len(history.Page.Entries) != 1 || len(history.Page.Runs) != 1 || !history.Page.Runs[0].InputReadOnly() {
			return fmt.Errorf("silent module input did not survive history reload: %+v", history.Page)
		}
		_, err = queueFixtureCommand(ctx, db, storage, node, "replace_turn", &protocol.CommandReplaceTurnPayload{
			Session: turn.Session, Turn: turn.ID, ExpectedHead: turn.ID, ExpectedRevision: session.Revision,
			ExpectedHistoryRevision: history.Page.Revision, Message: protocol.ConversationInput{Text: "Forged"},
		}, now)
		if !privateBotFault(err, protocol.ErrorCodeInvalidRequest) {
			return fmt.Errorf("module history input was editable: %v", err)
		}
		out, err := queueFixtureCommand(ctx, db, storage, node, "submit_turn", &protocol.CommandSubmitTurnPayload{
			Session: turn.Session, ExpectedRevision: session.Revision, Message: protocol.ConversationInput{Text: "My next message"},
		}, now)
		if err != nil {
			return err
		}
		next := out.Data.(protocol.QueuedTurn)
		if next.Config.Silent || next.InputSpeaker == nil || next.InputSpeaker.Kind != protocol.ConversationSpeakerUser {
			return fmt.Errorf("interactive input inherited module silence or attribution")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
