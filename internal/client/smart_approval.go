package client

import (
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// EffectivePermission normalizes a permission enum received from a peer (which
// may retain an unknown future enum under PeerData tolerance) so unknown
// values always fall back to PermissionAsk instead of elevated privilege.
func EffectivePermission(value protocol.Permission) protocol.Permission {
	return link.NormalizePeerPermission(value)
}

// SupportsSmartApproval reports whether the connected target advertised opt-in
// Smart approval support.
func (client *Client) SupportsSmartApproval() bool {
	if cap, ok := client.transport.(interface{ PeerSmartApproval() (bool, bool) }); ok {
		if supported, known := cap.PeerSmartApproval(); known {
			return supported
		}
	}
	client.mu.RLock()
	supported := client.connection.SmartApproval
	client.mu.RUnlock()
	return supported
}

func (client *Client) validateCommandPermission(command protocol.Command) error {
	perm, present := commandPermission(command)
	if !present {
		return nil
	}
	if !perm.Known() {
		return link.ValidatePermissionForPeer(perm, false)
	}
	if perm != protocol.PermissionSmart {
		return nil
	}
	if cap, ok := client.transport.(interface{ PeerSmartApproval() (bool, bool) }); ok {
		if supported, known := cap.PeerSmartApproval(); known && !supported {
			return link.ValidatePermissionForPeer(perm, false)
		}
	}
	client.mu.RLock()
	conn := client.connection
	client.mu.RUnlock()
	if conn.Route != nil && *conn.Route != link.RouteLocal && !conn.SmartApproval {
		return link.ValidatePermissionForPeer(perm, false)
	}
	return nil
}

func commandPermission(command protocol.Command) (protocol.Permission, bool) {
	switch v := command.Data.(type) {
	case *protocol.CommandCreateSessionPayload:
		if v != nil && v.Config != nil {
			return v.Config.Permission, true
		}
	case *protocol.CommandCreateSessionAtPayload:
		if v != nil && v.Config != nil {
			return v.Config.Permission, true
		}
	case *protocol.CommandSetSessionConfigPayload:
		if v != nil {
			return v.Config.Permission, true
		}
	case *protocol.ConversationStart:
		if v != nil && v.Config != nil {
			return v.Config.Permission, true
		}
	case *protocol.SessionImport:
		if v != nil {
			return v.Config.Permission, true
		}
	case *protocol.CommandResolvePluginModelPayload:
		if v != nil && v.Config != nil {
			return v.Config.Permission, true
		}
	case *protocol.StartProjectTaskInput:
		if v != nil && v.Permission != nil {
			return *v.Permission, true
		}
	case *protocol.Defaults:
		if v != nil && v.Config != nil {
			return v.Config.Permission, true
		}
	}
	return "", false
}
