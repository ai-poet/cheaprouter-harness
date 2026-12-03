package node

import (
	"context"
	"database/sql"
	"slices"

	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

var _ moduleapi.DirectoryTurnHost = nodeModuleHost{}

func (h nodeModuleHost) QueueModuleTurn(ctx context.Context, request protocol.RequestID, bot protocol.RoleID, message protocol.ConversationInput) (protocol.QueuedTurn, error) {
	if h.moduleID == "" || !slices.ContainsFunc(h.node.registeredModules, func(m registeredModule) bool { return m.id == h.moduleID }) {
		return protocol.QueuedTurn{}, permissionDenied()
	}
	if h.turnCaller != (protocol.NodeID{}) && h.turnCaller != h.LocalNodeID() {
		return protocol.QueuedTurn{}, permissionDenied()
	}
	if err := h.node.ctx.Err(); err != nil {
		return protocol.QueuedTurn{}, unavailable()
	}
	if user, ok := store.UserFromContext(ctx); ok && !user.Local {
		return protocol.QueuedTurn{}, permissionDenied()
	}
	if h.turnSession == (protocol.SessionID{}) {
		// Only the profile service receives a host without a captured turn.
		var local protocol.User
		if err := h.node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
			var err error
			local, err = store.LocalUser(ctx, db)
			return err
		}); err != nil {
			return protocol.QueuedTurn{}, err
		}
		ctx = store.WithCapturedUser(store.WithUser(ctx, local), local.ID)
	}
	turn, err := writeModuleHost(ctx, h, func(db *sql.Conn) (protocol.QueuedTurn, []protocol.Event, error) {
		return store.QueueModuleTurn(ctx, db, h.LocalNodeID(), h.node.profile.Ownership.Path, h.moduleID, request, bot, message)
	})
	if err == nil {
		h.node.agent.Wake()
	}
	return turn, err
}
