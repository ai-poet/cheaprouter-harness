package link

import (
	"sync/atomic"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// ProductVersion is the default when no runtime override has been set.
//
// Deprecated: Use CurrentProductVersion and SetProductVersion. Legacy writes
// to this variable must finish before any concurrent use of Link.
var ProductVersion = "0.5.11"

var productVersionState atomic.Pointer[string]

// SetProductVersion sets the runtime product version. An empty string restores
// the default.
func SetProductVersion(version string) {
	if version == "" {
		productVersionState.Store(nil)
		return
	}
	productVersionState.Store(&version)
}

// CurrentProductVersion returns the active product version.
func CurrentProductVersion() string {
	if version := productVersionState.Load(); version != nil {
		return *version
	}
	return ProductVersion
}

func CheckHost(hostProtocol *uint16, hostVersion *string) error {
	local := uint16(protocol.VERSION)
	version := CurrentProductVersion()
	return checkCompatibility(&local, &version, hostProtocol, hostVersion)
}

func checkCompatibility(controllerProtocol *uint16, controllerVersion *string, hostProtocol *uint16, hostVersion *string) error {
	if controllerProtocol != nil && hostProtocol != nil && *controllerProtocol == *hostProtocol {
		return nil
	}
	updateHost := false
	message := "Controller protocol could not be verified; update the controller"
	switch {
	case controllerProtocol == nil:
	case hostProtocol == nil:
		updateHost = true
		message = "Host protocol could not be verified; update Host"
	case *controllerProtocol > *hostProtocol:
		updateHost = true
		message = "Host protocol is older; update Host"
	default:
		message = "Host protocol is newer; update the controller"
	}
	return &protocol.Fault{
		Code: protocol.ErrorCodeConflict, Message: message,
		Details: &protocol.FaultDetails{
			Kind: "version_mismatch",
			Data: protocol.FaultDetailsVersionMismatchPayload{
				Controller: controllerVersion, Host: hostVersion,
				ControllerProtocol: controllerProtocol, HostProtocol: hostProtocol,
				UpdateHost: updateHost, Unverified: controllerProtocol == nil || hostProtocol == nil,
			},
		},
	}
}

// SupportsSmartApproval reports whether an inspected peer advertised opt-in
// Smart approval support. Older peers omit this field and default to false.
func SupportsSmartApproval(info PeerInfo) bool {
	return info.SmartApproval
}

// NormalizePeerPermission maps any unknown permission enum received from a
// peer (decoded under PeerData tolerance) down to PermissionAsk so an unknown
// enum never resolves to elevated authority.
func NormalizePeerPermission(value protocol.Permission) protocol.Permission {
	return value.Effective()
}

// NegotiatePermissionForPeer adapts a permission value for a peer whose Smart
// approval capability is peerSupportsSmart. Unknown values and unsupported
// Smart requests always downgrade to PermissionAsk, never to Project or Full.
func NegotiatePermissionForPeer(requested protocol.Permission, peerSupportsSmart bool) protocol.Permission {
	effective := requested.Effective()
	if effective == protocol.PermissionSmart && !peerSupportsSmart {
		return protocol.PermissionAsk
	}
	return effective
}

// ValidatePermissionForPeer rejects unknown permission enums and refuses
// sending PermissionSmart to a peer that has not advertised support.
func ValidatePermissionForPeer(requested protocol.Permission, peerSupportsSmart bool) error {
	if !requested.Known() {
		return &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "unsupported permission mode"}
	}
	if requested == protocol.PermissionSmart && !peerSupportsSmart {
		return &protocol.Fault{Code: protocol.ErrorCodeConflict, Message: "remote Host does not support Smart approval"}
	}
	return nil
}
