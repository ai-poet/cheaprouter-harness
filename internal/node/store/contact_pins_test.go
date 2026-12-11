package store

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestNormalizeContactKey(t *testing.T) {
	t.Parallel()
	roleID := protocol.NewRoleID()
	teamID := protocol.NewTeamID()
	valid := []struct{ raw, want string }{
		{"team:default", DefaultGroupContactKey},
		{"  team: default  ", DefaultGroupContactKey},
		{"role:" + roleID.String(), "role:" + roleID.String()},
		{"team:" + teamID.String(), "team:" + teamID.String()},
		{"bot:default", "bot:default"},
		{"bot:helper-1", "bot:helper-1"},
	}
	for _, tc := range valid {
		if got := NormalizeContactKey(tc.raw); got != tc.want {
			t.Errorf("NormalizeContactKey(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	invalidKeys := []string{
		"", "   ", "team", "role:not-a-uuid", "team:not-a-uuid",
		"unknown:123", "bot:", "bot:a:b", "bot:has space", "bot:ct\nrl", "bot:ct\x00rl",
	}
	for _, raw := range invalidKeys {
		if got := NormalizeContactKey(raw); got != "" {
			t.Errorf("NormalizeContactKey(%q) = %q, want empty", raw, got)
		}
	}
}

func TestContactPinningCRUDIsolationAndRemovalCleanup(t *testing.T) {
	storage, _, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		local, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		userCtx := WithUser(ctx, local)

		if _, err := SetContactPinned(userCtx, db, "invalid", true, now); !privateBotFault(err, protocol.ErrorCodeInvalidRequest) {
			return fmt.Errorf("invalid contact key = %v, want invalid_request", err)
		}

		// Pin default group and verify read + single query.
		pinned, err := SetContactPinned(userCtx, db, DefaultGroupContactKey, true, now)
		if err != nil {
			return err
		}
		if pinned[DefaultGroupContactKey] != now.UnixMilli() {
			return fmt.Errorf("pinned[%q] = %d, want %d", DefaultGroupContactKey, pinned[DefaultGroupContactKey], now.UnixMilli())
		}
		ts, ok, err := IsContactPinned(userCtx, db, "team: default")
		if err != nil || !ok || ts != now.UnixMilli() {
			return fmt.Errorf("IsContactPinned = (%d, %v, %v)", ts, ok, err)
		}

		// Create a role and team, pin both, and verify removal cleans up their pins.
		role := protocol.DefaultRoleProfile()
		role.ID, role.Key, role.Name = protocol.NewRoleID(), "pin-role", "Pin Role"
		role.Model = &protocol.RoleModel{Provider: base.Config.Provider, Model: base.Config.Model}
		role, err = putRole(userCtx, db, role, 0)
		if err != nil {
			return err
		}
		team := protocol.DefaultTeamProfile()
		team.ID, team.Key, team.Name = protocol.NewTeamID(), "pin-team", "Pin Team"
		team.Members = []protocol.RoleID{role.ID}
		team, err = putTeam(userCtx, db, team, 0)
		if err != nil {
			return err
		}
		roleKey := "role:" + role.ID.String()
		teamKey := "team:" + team.ID.String()
		if _, err := SetContactPinned(userCtx, db, roleKey, true, now.Add(time.Second)); err != nil {
			return err
		}
		if _, err := SetContactPinned(userCtx, db, teamKey, true, now.Add(2*time.Second)); err != nil {
			return err
		}
		all, err := ReadPinnedContacts(userCtx, db)
		if err != nil || len(all) != 3 {
			return fmt.Errorf("ReadPinnedContacts = %v, %v", all, err)
		}

		// Unpin default group.
		afterUnpin, err := SetContactPinned(userCtx, db, DefaultGroupContactKey, false, now)
		if err != nil {
			return err
		}
		if _, exists := afterUnpin[DefaultGroupContactKey]; exists {
			return fmt.Errorf("default group still pinned after unpin: %v", afterUnpin)
		}

		// Removing role and team cleans up their pin entries.
		if _, _, err := ExecuteTeamCommand(userCtx, db, protocol.Command{
			Kind: "remove_role",
			Data: &protocol.CommandRemoveRolePayload{Role: role.ID, ExpectedRevision: role.Revision},
		}); err != nil {
			return err
		}
		if _, ok, err := IsContactPinned(userCtx, db, roleKey); err != nil || ok {
			return fmt.Errorf("removed role pin persisted: ok=%v err=%v", ok, err)
		}
		teams, err := ReadTeams(userCtx, db)
		if err != nil {
			return err
		}
		var teamRev uint64
		for _, tm := range teams {
			if tm.ID == team.ID {
				teamRev = tm.Revision
			}
		}
		if _, _, err := ExecuteTeamCommand(userCtx, db, protocol.Command{
			Kind: "remove_team",
			Data: &protocol.CommandRemoveTeamPayload{Team: team.ID, ExpectedRevision: teamRev},
		}); err != nil {
			return err
		}
		if _, ok, err := IsContactPinned(userCtx, db, teamKey); err != nil || ok {
			return fmt.Errorf("removed team pin persisted: ok=%v err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
