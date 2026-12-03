package store

import (
	"context"
	"database/sql"
	"errors"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const maxBotNoteBytes = 64 * 1024

// ReadBotMemory reads the canonical role's private note in the caller's read
// snapshot. A note that has never been saved has revision zero.
func ReadBotMemory(ctx context.Context, db *sql.Conn, role protocol.RoleID) (protocol.BotMemory, error) {
	if _, err := privateBotRole(ctx, db, role); err != nil {
		return protocol.BotMemory{}, err
	}
	value, _, err := readBotNote(ctx, db, role)
	return value, err
}

func readBotNote(ctx context.Context, db *sql.Conn, role protocol.RoleID) (protocol.BotMemory, sql.NullString, error) {
	value := protocol.BotMemory{Role: role}
	var undo sql.NullString
	err := db.QueryRowContext(ctx, "SELECT revision,text,undo FROM bot_notes WHERE role=?1", role.String()).
		Scan(&value.Revision, &value.Text, &undo)
	if errors.Is(err, sql.ErrNoRows) {
		return value, undo, nil
	}
	if err != nil {
		return protocol.BotMemory{}, sql.NullString{}, err
	}
	value.CanUndo = undo.Valid
	return value, undo, nil
}

// SaveBotMemory replaces the note and retains its previous text for one undo.
// It runs within the caller's Handle.Write callback.
func SaveBotMemory(ctx context.Context, db *sql.Conn, role protocol.RoleID, expected uint64, text string) (protocol.BotMemory, error) {
	if _, err := privateBotRole(ctx, db, role); err != nil {
		return protocol.BotMemory{}, err
	}
	if len(text) > maxBotNoteBytes || !utf8.ValidString(text) {
		return protocol.BotMemory{}, invalid("bot note is invalid or exceeds the limit")
	}
	current, _, err := readBotNote(ctx, db, role)
	if err != nil {
		return protocol.BotMemory{}, err
	}
	if err := checkRevision(current.Revision, expected); err != nil {
		return protocol.BotMemory{}, err
	}
	revision, err := nextRevision(current.Revision)
	if err != nil {
		return protocol.BotMemory{}, err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO bot_notes(role,revision,text,undo) VALUES(?1,?2,?3,?4)
ON CONFLICT(role) DO UPDATE SET revision=excluded.revision,text=excluded.text,undo=excluded.undo`,
		role.String(), revision, text, current.Text)
	if err != nil {
		return protocol.BotMemory{}, err
	}
	return protocol.BotMemory{Role: role, Revision: revision, Text: text, CanUndo: true}, nil
}

// UndoBotMemory restores and consumes the saved undo text, without rewinding
// the revision. It runs within the caller's Handle.Write callback.
func UndoBotMemory(ctx context.Context, db *sql.Conn, role protocol.RoleID, expected uint64) (protocol.BotMemory, error) {
	if _, err := privateBotRole(ctx, db, role); err != nil {
		return protocol.BotMemory{}, err
	}
	current, undo, err := readBotNote(ctx, db, role)
	if err != nil {
		return protocol.BotMemory{}, err
	}
	if err := checkRevision(current.Revision, expected); err != nil {
		return protocol.BotMemory{}, err
	}
	if !undo.Valid {
		return protocol.BotMemory{}, fault(protocol.ErrorCodeConflict, "bot note has nothing to undo")
	}
	revision, err := nextRevision(current.Revision)
	if err != nil {
		return protocol.BotMemory{}, err
	}
	_, err = db.ExecContext(ctx, "UPDATE bot_notes SET revision=?2,text=?3,undo=NULL WHERE role=?1", role.String(), revision, undo.String)
	if err != nil {
		return protocol.BotMemory{}, err
	}
	return protocol.BotMemory{Role: role, Revision: revision, Text: undo.String}, nil
}
