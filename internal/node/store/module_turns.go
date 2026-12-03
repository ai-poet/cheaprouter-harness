package store

import (
	"context"
	"database/sql"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/admission"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// QueueModuleTurn is only called by the registered native host, not by wire
// commands. The ordinary start path binds the Bot and serializes reuse with
// interactive starts and the scheduler.
func QueueModuleTurn(ctx context.Context, db *sql.Conn, node protocol.NodeID, profile, module string, id protocol.RequestID, bot protocol.RoleID, message protocol.ConversationInput) (protocol.QueuedTurn, []protocol.Event, error) {
	var zero protocol.QueuedTurn
	user, ok := UserFromContext(ctx)
	if !ok || !user.Local || module == "" {
		return zero, nil, fault(protocol.ErrorCodePermissionDenied, "directory module turns require a registered local module")
	}
	if _, ordered := id.CreatedAt(); !ordered {
		return zero, nil, invalid("a time-ordered module turn request ID is required")
	}
	draft := protocol.DefaultConversationStart()
	draft.Association, draft.ReuseExisting, draft.Message = protocol.NewBotDiscussion(bot), true, message
	request := protocol.NewRequest(node, protocol.Command{Kind: "start_session", Data: &draft})
	request.ID = id
	body, err := encode(request)
	if err != nil {
		return zero, nil, err
	}
	prior, err := admission.Admit(ctx, db, node, request, body)
	if err != nil {
		return zero, nil, err
	}
	if prior != nil {
		if prior.Fault != nil {
			return zero, nil, prior.Fault
		}
		turn, err := providerPayload[protocol.QueuedTurn](protocol.Command{Data: prior.Output.Data})
		if err != nil || prior.Output.Kind != "queued_turn" {
			return zero, nil, fault(protocol.ErrorCodeConflict, "request does not belong to this module")
		}
		run, err := ReadAgentRun(ctx, db, turn.ID)
		if err != nil {
			return zero, nil, err
		}
		if run.Module != module {
			return zero, nil, fault(protocol.ErrorCodeConflict, "request does not belong to this module")
		}
		return turn, nil, nil
	}
	out, events, err := startSession(ctx, db, node, profile, node, request)
	if err != nil {
		return zero, nil, err
	}
	turn := out.Data.(protocol.QueuedTurn)
	run, err := ReadAgentRun(ctx, db, turn.ID)
	if err != nil {
		return zero, nil, err
	}
	run.Module = module
	if err := putAgentRun(ctx, db, run); err != nil {
		return zero, nil, err
	}
	if err := admission.Complete(ctx, db, node, id, link.Response{Output: out}); err != nil {
		return zero, nil, err
	}
	return turn, events, nil
}
