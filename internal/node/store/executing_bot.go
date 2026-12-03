package store

import (
	"context"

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
