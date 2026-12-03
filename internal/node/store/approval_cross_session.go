package store

import (
	"context"
	"database/sql"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// checkCrossSessionApproval narrows the explicit cross-conversation path
// without changing decisions submitted in the conversation's own UI.
func checkCrossSessionApproval(ctx context.Context, db *sql.Conn, input protocol.CommandResolveApprovalPayload, approval protocol.ConversationApproval) error {
	from := *input.FromSession
	if from == input.Session {
		return fault(protocol.ErrorCodePermissionDenied, "cross-session approval cannot target its own session")
	}
	if input.Decision.Kind != "approve" && input.Decision.Kind != "deny" {
		return invalid("cross-session approval requires a one-off approve or deny")
	}
	user, err := CurrentUser(ctx, db)
	if err != nil {
		return err
	}
	if !user.Local {
		return fault(protocol.ErrorCodePermissionDenied, "cross-session approval requires a local controller")
	}
	for _, id := range []protocol.SessionID{from, input.Session} {
		if err := CheckPresentSessionAccess(ctx, db, id); err != nil {
			return err
		}
	}
	run, err := ReadAgentRun(ctx, db, approval.Turn)
	if err != nil {
		return err
	}
	if run.Session != input.Session || run.Speaker == nil || run.Speaker.Kind != protocol.ConversationSpeakerBot || run.Speaker.ID == "" {
		return fault(protocol.ErrorCodePermissionDenied, "cross-session approval must belong to a Bot run")
	}
	owner, err := OriginalTurnUser(ctx, db, run.Turn)
	if err != nil {
		return err
	}
	tenant, err := CapturedUser(ctx, db)
	if err != nil {
		return err
	}
	if owner.ID != tenant {
		return fault(protocol.ErrorCodePermissionDenied, "approval belongs to another execution tenant")
	}
	group, err := ReadSession(ctx, db, input.Session)
	if err != nil {
		return err
	}
	if group.Delegation != nil || !group.Association.IsDirectoryDiscussion() {
		return fault(protocol.ErrorCodePermissionDenied, "cross-session approval requires another directory discussion")
	}
	return nil
}
