package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func privateBotFixture(t *testing.T) (*Handle, context.Context, protocol.RoleProfile) {
	t.Helper()
	_, _, storage := schemaFixture(t)
	ctx := t.Context()
	var owner context.Context
	role := protocol.DefaultRoleProfile()
	role.ID, role.Key, role.Name = protocol.NewRoleID(), "review", "Review"
	role.Description, role.Instructions = "Review changes", "Start with the diff"
	role.Skills = []string{"existing-skill"}
	err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		user, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		owner = WithUser(ctx, user)
		role, err = putRole(owner, db, role, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return storage.Node, owner, role
}

func privateBotFault(err error, code protocol.ErrorCode) bool {
	var fault *protocol.Fault
	return errors.As(err, &fault) && fault.Code == code
}

func TestBotMemoryRevisionsAndEmptyUndo(t *testing.T) {
	db, owner, role := privateBotFixture(t)
	assertRead := func(want protocol.BotMemory) {
		t.Helper()
		var got protocol.BotMemory
		err := db.Read(owner, func(conn *sql.Conn) error {
			var err error
			got, err = ReadBotMemory(owner, conn, role.ID)
			return err
		})
		if err != nil || got != want {
			t.Fatalf("read note: got %+v, want %+v, err %v", got, want, err)
		}
	}
	assertRead(protocol.BotMemory{Role: role.ID})

	for _, step := range []struct {
		name     string
		save     bool
		text     string
		expected uint64
		revision uint64
		result   string
		canUndo  bool
		fault    protocol.ErrorCode
	}{
		{name: "first save", save: true, text: "  private text\n", revision: 1, result: "  private text\n", canUndo: true},
		{name: "stale save", save: true, text: "stale", fault: protocol.ErrorCodeRevisionConflict},
		{name: "stale undo", fault: protocol.ErrorCodeRevisionConflict},
		{name: "undo to initial empty text", expected: 1, revision: 2},
		{name: "undo is consumed", expected: 2, fault: protocol.ErrorCodeConflict},
		{name: "second save", save: true, text: "new", expected: 2, revision: 3, result: "new", canUndo: true},
		{name: "clear text", save: true, expected: 3, revision: 4, canUndo: true},
		{name: "undo clear", expected: 4, revision: 5, result: "new"},
	} {
		t.Run(step.name, func(t *testing.T) {
			var got protocol.BotMemory
			err := db.Write(owner, func(conn *sql.Conn) error {
				var err error
				if step.save {
					got, err = SaveBotMemory(owner, conn, role.ID, step.expected, step.text)
				} else {
					got, err = UndoBotMemory(owner, conn, role.ID, step.expected)
				}
				return err
			})
			if step.fault != "" {
				if !privateBotFault(err, step.fault) {
					t.Fatalf("want fault %s, got %v", step.fault, err)
				}
				return
			}
			want := protocol.BotMemory{Role: role.ID, Revision: step.revision, Text: step.result, CanUndo: step.canUndo}
			if err != nil || got != want {
				t.Fatalf("write note: got %+v, want %+v, err %v", got, want, err)
			}
			assertRead(want)
		})
	}
	if err := db.Read(owner, func(conn *sql.Conn) error {
		stored, err := readUserConfiguration[protocol.RoleProfile](owner, conn, "roles", role.ID.String())
		if err != nil {
			return err
		}
		if stored == nil || !reflect.DeepEqual(*stored, role) {
			return fmt.Errorf("note mutation changed role configuration: %+v", stored)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
