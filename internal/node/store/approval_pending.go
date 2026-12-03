package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// PendingSessionApprovalRow pairs a pending approval with its canonical tool request.
type PendingSessionApprovalRow struct {
	Approval  protocol.ConversationApproval
	Tool      string
	Arguments json.RawMessage
}

// ListPendingSessionApprovals lists pending tool approvals for one accessible
// session in insertion order, from the caller's read snapshot.
func ListPendingSessionApprovals(ctx context.Context, db *sql.Conn, session protocol.SessionID) ([]PendingSessionApprovalRow, error) {
	if err := CheckPresentSessionAccess(ctx, db, session); err != nil {
		return nil, err
	}
	approvals, err := readBodies[protocol.ConversationApproval](ctx, db,
		`SELECT body FROM agent_approvals WHERE json_extract(body,'$.session')=?1
		AND json_extract(body,'$.state')='pending' ORDER BY rowid`, session.String())
	if err != nil {
		return nil, err
	}
	rows := make([]PendingSessionApprovalRow, 0, len(approvals))
	for _, value := range approvals {
		call, err := approvalRequest(ctx, db, value)
		if err != nil {
			return nil, err
		}
		rows = append(rows, PendingSessionApprovalRow{Approval: value, Tool: call.Name, Arguments: call.Arguments})
	}
	return rows, nil
}
