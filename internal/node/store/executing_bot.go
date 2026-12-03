package store

import (
	"context"
	"database/sql"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type executingBotKey struct{}

// WithExecutingBot binds a role chosen by the Node for this invocation.
// A zero ID clears a role inherited from a caller's context.
func WithExecutingBot(ctx context.Context, role protocol.RoleID) context.Context {
	return context.WithValue(ctx, executingBotKey{}, role)
}

func ExecutingBotFromContext(ctx context.Context) (protocol.RoleID, bool) {
	role, _ := ctx.Value(executingBotKey{}).(protocol.RoleID)
	return role, role != (protocol.RoleID{})
}

// BotMemoryTurnScoped reports whether a turn's recorded request is unsuitable
// for private Bot tools. Delegation carries the root request to the child.
// Older requests kept plugin provenance in the body, except for transactions.
func BotMemoryTurnScoped(ctx context.Context, db *sql.Conn, turn protocol.TurnID) (bool, error) {
	var scoped bool
	err := db.QueryRowContext(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM turns t JOIN requests r ON r.id=t.request AND r.caller=t.caller
		WHERE t.id=?1 AND CASE WHEN json_valid(r.body) THEN json_type(r.body,'$.plugin') IS NULL ELSE 0 END
	)`, turn.String()).Scan(&scoped)
	return scoped, err
}

// CheckBotMemoryTurn fences a cancelled run inside the same transaction as
// the note access, rather than relying solely on the engine's cancellation.
func CheckBotMemoryTurn(ctx context.Context, db *sql.Conn, turn protocol.TurnID) error {
	_, err := activeAgentRun(ctx, db, turn)
	return err
}
