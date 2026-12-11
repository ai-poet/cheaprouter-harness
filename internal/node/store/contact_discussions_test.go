package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/admission"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestDirectoryDiscussionReuseArchiveAndRunningProtection(t *testing.T) {
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		local, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		ctx := WithUser(ctx, local)
		bot := protocol.DefaultRoleProfile()
		bot.ID, bot.Key, bot.Name = protocol.NewRoleID(), "directory-bot", "Directory Bot"
		bot.Model = &protocol.RoleModel{Provider: base.Config.Provider, Model: base.Config.Model}
		if _, err := putRole(ctx, db, bot, 0); err != nil {
			return err
		}
		team := protocol.DefaultTeamProfile()
		team.ID, team.Key, team.Name = protocol.NewTeamID(), "directory-team", "Directory Team"
		team.Members = []protocol.RoleID{bot.ID}
		if _, err := putTeam(ctx, db, team, 0); err != nil {
			return err
		}
		create := func(association *protocol.ConversationAssociation, reuse bool) (protocol.Session, []protocol.Event, error) {
			out, events, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Association: association, ReuseExisting: reuse})
			if err != nil {
				return protocol.Session{}, nil, err
			}
			return out.Data.(protocol.Session), events, nil
		}
		botContact, teamContact := protocol.NewBotDiscussion(bot.ID), protocol.NewTeamDiscussion(team.ID)
		for _, invalid := range []protocol.CommandCreateSessionPayload{
			{Association: &protocol.ConversationAssociation{Namespace: "fixture", Kind: "bot", ID: bot.ID.String(), Bot: &bot.ID, RequestedDirectory: "bot"}},
			{Association: botContact, Project: new(protocol.ProjectID)},
			{Association: &protocol.ConversationAssociation{Namespace: protocol.DirectoryNamespace, Kind: "bot", ID: team.ID.String(), Bot: &bot.ID, RequestedDirectory: "bot"}},
		} {
			if _, _, err := createSession(ctx, db, node, storage.Profile, invalid); !privateBotFault(err, protocol.ErrorCodeInvalidRequest) {
				return fmt.Errorf("forged directory start: %v", err)
			}
		}
		if _, _, err := create(protocol.NewBotDiscussion(protocol.NewRoleID()), false); !privateBotFault(err, protocol.ErrorCodeNotFound) {
			return fmt.Errorf("missing Bot admitted: %v", err)
		}
		// A generic association with identical labels is not a directory entry.
		unverified := *botContact
		unverified.RequestedDirectory = ""
		if err := insertSessionAssociation(ctx, db, base.ID, unverified); err != nil {
			return err
		}
		first, _, err := create(botContact, true)
		if err != nil {
			return err
		}
		if first.ID == base.ID || !first.Association.IsDirectoryDiscussion() || first.Activity.Title != bot.Name {
			return fmt.Errorf("first directory session not verified: %+v", first)
		}
		body, err := json.Marshal(first)
		if err != nil {
			return err
		}
		var wire protocol.Session
		if err := json.Unmarshal(body, &wire); err != nil || !wire.Association.IsDirectoryDiscussion() {
			return fmt.Errorf("session wire roundtrip lost directory binding: %v", err)
		}
		teamSession, _, err := create(teamContact, true)
		if err != nil {
			return err
		}
		if teamSession.Roles.Team == nil || teamSession.Roles.Team.ID != team.ID {
			return fmt.Errorf("directory Team was not captured: %+v", teamSession.Roles)
		}
		message := protocol.ConversationInput{Text: "A local module wake"}
		requestID := protocol.NewOrderedRequestID()
		turn, _, err := QueueModuleTurn(ctx, db, node, storage.Profile, "fixture-module", requestID, bot.ID, message)
		if err != nil {
			return err
		}
		if turn.Session != first.ID || len(turn.Roles.Profiles) != 1 || turn.Roles.Profiles[0].ID != bot.ID {
			return fmt.Errorf("module did not reuse the Bot discussion: %+v", turn)
		}
		inv, _, err := ClaimNext(ctx, db, now)
		if err != nil {
			return err
		}
		if inv == nil || inv.Run.Turn != turn.ID || inv.Run.Module != "fixture-module" || inv.Message.Text != message.Text {
			return fmt.Errorf("module work not claimed with its captured origin: %+v", inv)
		}
		second, _, err := create(botContact, false)
		if err != nil {
			return err
		}
		reused, changes, err := create(botContact, true)
		if err != nil || second.ID == first.ID || reused.ID != second.ID || len(changes) != 0 {
			return fmt.Errorf("fresh and reuse did not select newest: %v", err)
		}
		running, err := ReadSession(ctx, db, first.ID)
		if err != nil || running.Archived || running.Revision != first.Revision {
			return fmt.Errorf("running directory was archived or revised: %+v, %v", running, err)
		}
		run, err := ReadAgentRun(ctx, db, turn.ID)
		if err != nil || run.Status != protocol.ConversationStatusRunning {
			return fmt.Errorf("active module turn was interrupted: %+v, %v", run, err)
		}
		replay, changes, err := QueueModuleTurn(ctx, db, node, storage.Profile, "fixture-module", requestID, bot.ID, message)
		if err != nil || replay.ID != turn.ID || len(changes) != 0 {
			return fmt.Errorf("module replay followed a changed active session: %+v, %v", replay, err)
		}
		if _, _, err := QueueModuleTurn(ctx, db, node, storage.Profile, "other-module", requestID, bot.ID, message); !privateBotFault(err, protocol.ErrorCodeConflict) {
			return fmt.Errorf("another module read the prior turn receipt: %v", err)
		}
		if _, _, err := FinishTurn(ctx, db, turn.ID, protocol.ConversationStatusCompleted, nil, now); err != nil {
			return err
		}
		third, events, err := create(botContact, false)
		if err != nil || third.ID == second.ID || len(events) != 3 {
			return fmt.Errorf("fresh start did not publish the two archives and new session: %d events, %v", len(events), err)
		}
		for _, id := range []protocol.SessionID{first.ID, second.ID, third.ID, teamSession.ID, base.ID} {
			got, err := ReadSession(ctx, db, id)
			if err != nil || got.Archived != (id == first.ID || id == second.ID) {
				return fmt.Errorf("unexpected archive state for %s: %v, %v", id, got.Archived, err)
			}
		}
		saved, err := ReadAgentRun(ctx, db, turn.ID)
		if err != nil || saved.Status != protocol.ConversationStatusCompleted {
			return fmt.Errorf("archive lost the retained turn: %+v, %v", saved, err)
		}
		next, _, err := QueueModuleTurn(ctx, db, node, storage.Profile, "fixture-module", protocol.NewOrderedRequestID(), bot.ID, message)
		if err != nil || next.Session != third.ID {
			return fmt.Errorf("new module wake did not follow the active directory session: %+v, %v", next, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDefaultGroupDirectoryDiscussionLifecycleAndDynamicRoles(t *testing.T) {
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		local, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		ctx := WithUser(ctx, local)

		// Remove any seeded roles to verify default group requires at least one role.
		if _, err := db.ExecContext(ctx, "DELETE FROM roles"); err != nil {
			return err
		}
		if _, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{
			Association:   protocol.NewDefaultTeamDiscussion(),
			ReuseExisting: true,
		}); !privateBotFault(err, protocol.ErrorCodePermissionDenied) {
			return fmt.Errorf("default group with zero roles = %v, want permission_denied", err)
		}

		// Reject forged default group association carrying a team ID.
		bogusTeam := protocol.NewTeamID()
		forged := protocol.NewDefaultTeamDiscussion()
		forged.Team = &bogusTeam
		if _, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{
			Association: forged,
		}); !privateBotFault(err, protocol.ErrorCodeInvalidRequest) {
			return fmt.Errorf("forged default group = %v, want invalid_request", err)
		}

		// Add first role with explicit model; clear defaults so defaultGroupRoleModel fallback is exercised.
		roleA := protocol.DefaultRoleProfile()
		roleA.ID, roleA.Key, roleA.Name = protocol.NewRoleID(), "alpha", "Alpha"
		roleA.Model = &protocol.RoleModel{Provider: base.Config.Provider, Model: base.Config.Model}
		roleA, err = putRole(ctx, db, roleA, 0)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM defaults"); err != nil {
			return err
		}

		out, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{
			Association:   protocol.NewDefaultTeamDiscussion(),
			ReuseExisting: true,
		})
		if err != nil {
			return err
		}
		groupSession := out.Data.(protocol.Session)
		if !groupSession.Association.IsDefaultTeamDiscussion() || groupSession.Roles.Team != nil ||
			groupSession.Roles.Execution != protocol.ConversationExecutionTeam || groupSession.Activity.Title != "Default group" {
			return fmt.Errorf("unexpected default group session: %+v", groupSession)
		}
		if groupSession.Config.Provider != base.Config.Provider || groupSession.Config.Model != base.Config.Model {
			return fmt.Errorf("default group did not resolve first role model: %+v", groupSession.Config)
		}

		// Wire round-trip must preserve IsDefaultTeamDiscussion.
		raw, err := json.Marshal(groupSession)
		if err != nil {
			return err
		}
		var wire protocol.Session
		if err := json.Unmarshal(raw, &wire); err != nil || !wire.Association.IsDefaultTeamDiscussion() {
			return fmt.Errorf("wire round-trip lost default group binding: %+v, %v", wire.Association, err)
		}

		// Reuse returns the same active default group session.
		reused, events, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{
			Association:   protocol.NewDefaultTeamDiscussion(),
			ReuseExisting: true,
		})
		if err != nil || reused.Data.(protocol.Session).ID != groupSession.ID || len(events) != 0 {
			return fmt.Errorf("default group reuse failed: %+v, events=%d, err=%v", reused, len(events), err)
		}

		// Add a second role AFTER session creation and address it in a follow-up turn.
		roleB := protocol.DefaultRoleProfile()
		roleB.ID, roleB.Key, roleB.Name = protocol.NewRoleID(), "beta", "Beta"
		roleB.Model = &protocol.RoleModel{Provider: base.Config.Provider, Model: base.Config.Model}
		roleB, err = putRole(ctx, db, roleB, 0)
		if err != nil {
			return err
		}

		msg := protocol.DefaultConversationInput()
		msg.Text = "Hey @Beta, handle this"
		msg.References = []protocol.ConversationReference{{
			Target: protocol.ConversationReferenceTarget{Kind: "agent", Data: protocol.RoleReference{ID: roleB.ID, Revision: roleB.Revision}},
			Label:  roleB.Name,
		}}
		req := protocol.NewRequest(node, protocol.Command{
			Kind: "submit_turn",
			Data: &protocol.CommandSubmitTurnPayload{
				Session:          groupSession.ID,
				ExpectedRevision: groupSession.Revision,
				Message:          msg,
			},
		})
		body, err := encode(req)
		if err != nil {
			return err
		}
		if _, err := admission.Admit(ctx, db, node, req, body); err != nil {
			return err
		}
		turnOut, _, err := ExecuteAgentCommand(ctx, db, node, storage.Profile, node, req, now)
		if err != nil {
			return err
		}
		turn := turnOut.Data.(protocol.QueuedTurn)
		if len(turn.Roles.Profiles) != 2 {
			return fmt.Errorf("default group turn did not dynamically include newly added role: %+v", turn.Roles.Profiles)
		}
		if turn.Speaker == nil || turn.Speaker.ID != roleB.ID.String() {
			return fmt.Errorf("default group turn speaker = %+v, want %s", turn.Speaker, roleB.ID)
		}
		// readTurnCapture must preserve speaker model for default group turns.
		captured, err := readTurnCapture(ctx, db, turn.ID)
		if err != nil {
			return err
		}
		if captured.Speaker == nil || captured.Speaker.ID != roleB.ID.String() || captured.Config.Model != base.Config.Model {
			return fmt.Errorf("readTurnCapture for default group = %+v", captured)
		}

		// agentStatisticsBudget fallback when session.Config.Model is empty.
		statSession := groupSession
		statSession.Config.Provider, statSession.Config.Model = protocol.ProviderID{}, ""
		if _, _, err := FinishTurn(ctx, db, turn.ID, protocol.ConversationStatusCompleted, nil, now); err != nil {
			return err
		}
		budget, err := agentStatisticsBudget(ctx, db, statSession)
		if err != nil || budget == nil || budget.Model != base.Config.Model {
			return fmt.Errorf("agentStatisticsBudget for default group = %+v, err=%v", budget, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
