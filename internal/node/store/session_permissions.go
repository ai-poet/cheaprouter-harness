package store

import "github.com/ai-poet/cheaprouter-harness/internal/protocol"

// withinSessionPermissions applies the same ceiling to reused children and
// sessions created by callbacks captured from an existing conversation.
// Unknown permission values always fail closed.
func withinSessionPermissions(source, target protocol.SessionConfig) bool {
	return (source.Mode != protocol.WorkModePlan || target.Mode == protocol.WorkModePlan) &&
		allowsTaskTurnPermission(source.Permission, target.Permission)
}
