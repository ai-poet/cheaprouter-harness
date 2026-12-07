package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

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
