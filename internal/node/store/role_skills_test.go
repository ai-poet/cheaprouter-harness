package store

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestRoleSkillsCRUDAndRevision(t *testing.T) {
	db, owner, role := privateBotFixture(t)
	schemaExecute(t, db, `UPDATE roles SET body=CAST(json_set(body,'$.future_setting','keep') AS BLOB) WHERE id=?1`, role.ID.String())
	put := func(expected uint64, skill protocol.RoleSkill) (protocol.RoleProfile, error) {
		var got protocol.RoleProfile
		err := db.Write(owner, func(conn *sql.Conn) error {
			var err error
			got, err = PutRoleSkill(owner, conn, role.ID, expected, skill)
			return err
		})
		return got, err
	}
	remove := func(expected uint64, id string) (protocol.RoleProfile, error) {
		var got protocol.RoleProfile
		err := db.Write(owner, func(conn *sql.Conn) error {
			var err error
			got, err = RemoveRoleSkill(owner, conn, role.ID, expected, id)
			return err
		})
		return got, err
	}
	setEnabled := func(expected uint64, id string, enabled bool) (protocol.RoleProfile, error) {
		var got protocol.RoleProfile
		err := db.Write(owner, func(conn *sql.Conn) error {
			var err error
			got, err = SetRoleSkillEnabled(owner, conn, role.ID, expected, id, enabled)
			return err
		})
		return got, err
	}
	read := func() []protocol.RoleSkill {
		t.Helper()
		var got []protocol.RoleSkill
		if err := db.Read(owner, func(conn *sql.Conn) error {
			var err error
			got, err = ReadRoleSkills(owner, conn, role.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	assertRole := func(got protocol.RoleProfile, err error, revision uint64) {
		t.Helper()
		want := role
		want.Revision = revision
		for _, skill := range read() {
			want.BotSkills = append(want.BotSkills, protocol.RoleSkillSummary{
				ID: skill.ID, Name: skill.Name, Description: skill.Description,
				Origin: skill.Origin, Enabled: skill.Enabled,
			})
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("role: got %+v, want %+v, err %v", got, want, err)
		}
	}
	if got := read(); got == nil || len(got) != 0 {
		t.Fatalf("empty skill list: %#v", got)
	}
	skill := protocol.RoleSkill{ID: " z-last ", Name: " Review ", Description: " Review a change ", Content: "\nPrivate skill body\n", Digest: "forged"}
	result, err := put(role.Revision, skill)
	assertRole(result, err, role.Revision+1)
	skills := read()
	if len(skills) != 1 {
		t.Fatalf("first skill: %#v", skills)
	}
	first := skills[0]
	if first.ID != "z-last" || first.Name != "Review" || first.Description != "Review a change" || first.Content != skill.Content ||
		!strings.HasPrefix(first.Digest, "sha256:") || len(first.Digest) != len("sha256:")+64 {
		t.Fatalf("stored skill: %#v", first)
	}
	skill.Digest = "another-forged-value"
	result, err = put(role.Revision+1, skill)
	assertRole(result, err, role.Revision+2)
	if second := read()[0]; !reflect.DeepEqual(second, first) {
		t.Fatalf("caller digest changed the stored skill: %#v", second)
	}
	skill.Content = "Updated private body"
	if _, err := put(role.Revision+1, skill); !privateBotFault(err, protocol.ErrorCodeRevisionConflict) {
		t.Fatalf("stale update: %v", err)
	}
	if _, err := remove(role.Revision+1, first.ID); !privateBotFault(err, protocol.ErrorCodeRevisionConflict) {
		t.Fatalf("stale removal: %v", err)
	}
	if _, err := setEnabled(role.Revision+1, first.ID, false); !privateBotFault(err, protocol.ErrorCodeRevisionConflict) {
		t.Fatalf("stale toggle: %v", err)
	}
	if got := read(); len(got) != 1 || !reflect.DeepEqual(got[0], first) {
		t.Fatalf("stale mutations changed private skills: %#v", got)
	}
	result, err = put(role.Revision+2, skill)
	assertRole(result, err, role.Revision+3)
	if second := read()[0]; second.Digest == first.Digest || second.Content != skill.Content {
		t.Fatalf("updated skill: %#v", second)
	}
	result, err = setEnabled(role.Revision+3, first.ID, false)
	assertRole(result, err, role.Revision+4)
	if got := read(); len(got) != 1 || got[0].IsEnabled() {
		t.Fatalf("disabled skill still enabled: %#v", got)
	}
	if _, err := setEnabled(role.Revision+4, "missing", true); !privateBotFault(err, protocol.ErrorCodeNotFound) {
		t.Fatalf("missing skill toggle: %v", err)
	}
	skill.ID = "a-first"
	skill.Origin = protocol.RoleSkillOriginCustom
	skill.Source = &protocol.RoleSkillSource{Kind: "global", Package: "builtin"}
	result, err = put(role.Revision+4, skill)
	assertRole(result, err, role.Revision+5)
	if got := read(); len(got) != 2 || got[0].ID != "a-first" || got[0].Origin != protocol.RoleSkillOriginCustom ||
		got[0].Source == nil || got[0].Source.Package != "builtin" || got[1].ID != "z-last" {
		t.Fatalf("skill order or metadata: %#v", got)
	}
	if _, err := remove(role.Revision+5, "missing"); !privateBotFault(err, protocol.ErrorCodeNotFound) {
		t.Fatalf("missing skill removal: %v", err)
	}
	result, err = remove(role.Revision+5, first.ID)
	assertRole(result, err, role.Revision+6)
	if got := read(); len(got) != 1 || got[0].ID != "a-first" {
		t.Fatalf("remaining skills: %#v", got)
	}
	if err := db.Read(owner, func(conn *sql.Conn) error {
		var body string
		var revision uint64
		err := conn.QueryRowContext(owner, `SELECT body,json_extract(body,'$.revision') FROM roles WHERE id=?1`, role.ID.String()).Scan(&body, &revision)
		if err != nil {
			return err
		}
		if revision != role.Revision+6 || !strings.Contains(body, `"future_setting":"keep"`) ||
			strings.Contains(body, skill.Content) || strings.Contains(body, first.Digest) {
			return fmt.Errorf("unexpected stored role metadata: %s", body)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBotPrivateDataRequiresCanonicalOwner(t *testing.T) {
	db, owner, role := privateBotFixture(t)
	skill := protocol.RoleSkill{ID: "review", Name: "Review", Description: "Review a change", Content: "Private skill"}
	var admin, controller context.Context
	err := db.Write(owner, func(conn *sql.Conn) error {
		user, err := CreateUser(owner, conn, "Other administrator")
		if err != nil {
			return err
		}
		if err := SetUserAdministrator(owner, conn, user.ID, true); err != nil {
			return err
		}
		admin = WithUser(owner, user)
		user, err = CreateUser(owner, conn, "Controller user")
		if err != nil {
			return err
		}
		source := protocol.NodeID{2}
		if _, err = conn.ExecContext(owner, "UPDATE users SET controller=?2 WHERE id=?1", user.ID.String(), source[:]); err != nil {
			return err
		}
		controller = WithUser(owner, user)
		if _, err = SaveBotMemory(owner, conn, role.ID, 0, "Private note"); err != nil {
			return err
		}
		role, err = PutRoleSkill(owner, conn, role.ID, role.Revision, skill)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(scoped context.Context, target protocol.RoleID, want protocol.ErrorCode) {
		t.Helper()
		for name, operation := range map[string]func(*sql.Conn) error{
			"read note": func(conn *sql.Conn) error {
				_, err := ReadBotMemory(scoped, conn, target)
				return err
			},
			"save note": func(conn *sql.Conn) error {
				_, err := SaveBotMemory(scoped, conn, target, 1, "replacement")
				return err
			},
			"undo note": func(conn *sql.Conn) error {
				_, err := UndoBotMemory(scoped, conn, target, 1)
				return err
			},
			"read skills": func(conn *sql.Conn) error {
				_, err := ReadRoleSkills(scoped, conn, target)
				return err
			},
			"put skill": func(conn *sql.Conn) error {
				_, err := PutRoleSkill(scoped, conn, target, role.Revision, skill)
				return err
			},
			"remove skill": func(conn *sql.Conn) error {
				_, err := RemoveRoleSkill(scoped, conn, target, role.Revision, skill.ID)
				return err
			},
			"toggle skill": func(conn *sql.Conn) error {
				_, err := SetRoleSkillEnabled(scoped, conn, target, role.Revision, skill.ID, false)
				return err
			},
		} {
			if err := db.Write(scoped, operation); !privateBotFault(err, want) {
				t.Errorf("%s: want %s, got %v", name, want, err)
			}
		}
	}
	check(admin, role.ID, protocol.ErrorCodeNotFound)
	check(configurationApplyContext(admin), role.ID, protocol.ErrorCodeNotFound)
	check(owner, protocol.NewRoleID(), protocol.ErrorCodeNotFound)
	check(t.Context(), role.ID, protocol.ErrorCodePermissionDenied)
	check(controller, role.ID, protocol.ErrorCodePermissionDenied)

	user, _ := UserFromContext(owner)
	source := protocol.NodeID{2}
	schemaExecute(t, db, `INSERT INTO configuration_follow_records(user,category,id,source,revision,digest,state,materialized,message)
VALUES(?1,'roles',?2,?3,1,'followed','applied',1,'')`, user.ID.String(), role.ID.String(), source[:])
	check(configurationApplyContext(owner), role.ID, protocol.ErrorCodePermissionDenied)
}

func TestBotPrivateDataCascadesOnRoleRemoval(t *testing.T) {
	db, owner, role := privateBotFixture(t)
	if err := db.Write(owner, func(conn *sql.Conn) error {
		if _, err := SaveBotMemory(owner, conn, role.ID, 0, "Private note"); err != nil {
			return err
		}
		skill := protocol.RoleSkill{ID: "review", Name: "Review", Description: "Review a change", Content: "Private skill"}
		updated, err := PutRoleSkill(owner, conn, role.ID, role.Revision, skill)
		if err != nil {
			return err
		}
		_, _, err = ExecuteTeamCommand(owner, conn, protocol.Command{
			Kind: "remove_role",
			Data: &protocol.CommandRemoveRolePayload{Role: role.ID, ExpectedRevision: updated.Revision},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"bot_notes", "role_skills"} {
		if count := schemaInteger(t, db, "SELECT count(*) FROM "+table); count != 0 {
			t.Errorf("%s kept %d rows for the deleted role", table, count)
		}
	}
}
