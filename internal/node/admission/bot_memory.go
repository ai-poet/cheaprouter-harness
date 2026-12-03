package admission

import "github.com/ai-poet/cheaprouter-harness/internal/protocol"

// AuthorizeBotMemoryTurn is separate from authenticated owner access in
// settings. Neither a roster nor a plugin can act as the executing Bot.
func AuthorizeBotMemoryTurn(executing, requested protocol.RoleID, plugin bool) error {
	if plugin || executing == (protocol.RoleID{}) || executing != requested {
		return &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "Bot memory is private to the executing Bot"}
	}
	return nil
}
