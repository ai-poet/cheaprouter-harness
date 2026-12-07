package store

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestRoleAvatarAppearance(t *testing.T) {
	role := protocol.DefaultRoleProfile()
	role.ID, role.Key, role.Name = protocol.NewRoleID(), "review", "Review"
	for icon, valid := range map[string]bool{
		"ow-fox-orange": true, "ow-bear-red-panda": true, "ow-invented": false,
		"bot-droid-blue": true, "bot-cat-black": false, "bot-unknown-blue": false,
		"avatar-fox": true, "avatar-k3f9x2a1": true, "avatar-" + strings.Repeat("a", 32): true,
		"code": true, "avatar-" + strings.Repeat("a", 33): false, "avatar-Fox": false,
		"avatar-fox-1": false, "avatar-": false, "fox": false,
	} {
		role.Appearance = &protocol.ProjectsAppearance{Icon: icon, Color: "teal"}
		if err := ValidateRole(role); (err == nil) != valid {
			t.Errorf("role icon %q: %v", icon, err)
		}
	}
	role.Appearance = &protocol.ProjectsAppearance{Icon: "ow-fox-orange", Color: "pink"}
	if ValidateRole(role) == nil {
		t.Error("an avatar passes with an unknown color")
	}
	for _, icon := range []string{"avatar-fox", "bot-droid-blue", "ow-fox-orange"} {
		if validateAppearance(protocol.ProjectsAppearance{Icon: icon, Color: "teal"}) == nil {
			t.Errorf("a project takes avatar %q", icon)
		}
	}
	// Teams keep project icons and seed-based avatars, not Bot portraits.
	team := protocol.DefaultTeamProfile()
	team.ID, team.Key, team.Name = protocol.NewTeamID(), "ship", "Ship"
	for icon, valid := range map[string]bool{"avatar-k3f9x2a1": true, "code": true, "avatar-Fox": false, "bot-droid-blue": false, "ow-fox-orange": false} {
		team.Appearance = &protocol.ProjectsAppearance{Icon: icon, Color: "none"}
		if err := ValidateTeam(team); (err == nil) != valid {
			t.Errorf("team icon %q: %v", icon, err)
		}
	}
}

func TestPutRolePreservesStoredAvatarIDs(t *testing.T) {
	_, _, storage := schemaFixture(t)
	ctx := t.Context()
	role := protocol.DefaultRoleProfile()
	role.ID, role.Key, role.Name = protocol.NewRoleID(), "portrait-test", "Portrait"
	for i, icon := range []string{"", "code", "avatar-fox", "bot-cat-teal", "ow-bear-red-panda"} {
		want := protocol.ProjectsAppearance{Icon: icon, Color: "teal"}
		if icon == "" {
			role.Appearance = nil
			want = protocol.ProjectsAppearance{Icon: protocol.BotAvatarFor(role.ID.String()), Color: "none"}
		} else {
			role.Appearance = &want
		}
		err := storage.Node.Write(ctx, func(db *sql.Conn) error {
			if _, err := putRole(ctx, db, role, uint64(i)); err != nil {
				return err
			}
			got, err := readUserConfiguration[protocol.RoleProfile](ctx, db, "roles", role.ID.String())
			if err != nil {
				return err
			}
			if got == nil || got.Appearance == nil || *got.Appearance != want {
				return fmt.Errorf("stored avatar %q: %+v, want %+v", icon, got, want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
