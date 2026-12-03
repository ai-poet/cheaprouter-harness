package moduleapi

import (
	"context"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// DirectoryTurnHost admits work for a Bot in the local user's directory.
// Use protocol.NewOrderedRequestID and keep the ID stable when checking an
// unconfirmed submission. The host
// binds the registered module; neither a module ID nor a Node is caller input.
type DirectoryTurnHost interface {
	QueueModuleTurn(ctx context.Context, request protocol.RequestID, bot protocol.RoleID, message protocol.ConversationInput) (protocol.QueuedTurn, error)
}

// DirectoryTurnServiceProvider is the background-service counterpart to
// DirectoryTurnHost on a module's turn-scoped Host. A module implementing
// this method opens its service in place of OpenModuleService.
type DirectoryTurnServiceProvider interface {
	OpenDirectoryTurnService(ctx context.Context, profilePath string, host DirectoryTurnHost) (ModuleService, error)
}
