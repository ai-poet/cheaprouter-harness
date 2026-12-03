package node

import (
	"context"
	"database/sql"

	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func (h nodeModuleHost) checkModuleApprovalCaller(ctx context.Context) error {
	if h.node == nil || h.moduleID == "" || len(h.node.registeredModules) == 0 {
		return permissionDenied()
	}
	user, authenticated := store.UserFromContext(ctx)
	if authenticated && !user.Local {
		return permissionDenied()
	}
	// A turn host must retain its authenticated context and original caller.
	// A paired controller can share the local user's identity, but is not local.
	if h.turnSession != (protocol.SessionID{}) && (!authenticated || h.turnCaller != h.node.ID()) {
		return permissionDenied()
	}
	return nil
}

func (node *Node) resolveModuleApproval(ctx context.Context, input protocol.CommandResolveApprovalPayload) (protocol.ConversationApproval, error) {
	unlock := node.agent.LockDecision(protocol.Command{Kind: "resolve_approval"})
	defer unlock()
	publication := node.agent.LockPublication()
	var value protocol.ConversationApproval
	var events []protocol.Event
	err := node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error {
		if err := store.CheckPresentSessionAccess(ctx, db, input.Session); err != nil {
			return err
		}
		var err error
		value, events, err = store.ResolveApproval(ctx, db, input)
		if err != nil {
			return err
		}
		_, err = store.RecordEvents(ctx, db, node.ID(), events)
		return err
	})
	if err == nil && len(events) != 0 {
		node.conversationEvents(events)
	}
	publication()
	if err != nil {
		return protocol.ConversationApproval{}, err
	}
	if len(events) != 0 {
		node.publish()
		node.agent.Committed()
	}
	return value, nil
}
