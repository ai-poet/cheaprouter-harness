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
// Implementation is deferred to B0-3. Both methods must require a local or
// internal caller and session access. Resolution must reject the module's own
// active turn session and accept only one-time decisions.
type SessionApprovalHost interface {
	ListPendingSessionApprovals(ctx context.Context, session protocol.SessionID) ([]PendingSessionApproval, error)
	ResolveSessionApproval(ctx context.Context, session protocol.SessionID, approval protocol.ApprovalID, decision protocol.ConversationDecision) (protocol.ConversationApproval, error)
}
