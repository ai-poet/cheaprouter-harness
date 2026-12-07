package moduleapi

import (
	"context"
	"encoding/json"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// PendingSessionApproval describes a pending tool approval in a session.
type PendingSessionApproval struct {
	Approval  protocol.ConversationApproval
	Tool      string
	Arguments json.RawMessage
}

// SessionApprovalHost is an optional cross-session approval capability.
// Both methods require a local or internal caller with session access.
// Resolution accepts only deny and cannot target the module's own turn session.
// A module cannot attest to a user's one-off approval.
type SessionApprovalHost interface {
	ListPendingSessionApprovals(ctx context.Context, session protocol.SessionID) ([]PendingSessionApproval, error)
	ResolveSessionApproval(ctx context.Context, session protocol.SessionID, approval protocol.ApprovalID, decision protocol.ConversationDecision) (protocol.ConversationApproval, error)
}
