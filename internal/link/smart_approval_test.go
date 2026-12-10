package link

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol/wire"
)

func TestSmartApprovalCompatibilityNegotiation(t *testing.T) {
	t.Parallel()

	if SupportsSmartApproval(PeerInfo{}) {
		t.Fatal("zero PeerInfo must not advertise Smart approval")
	}
	if !SupportsSmartApproval(PeerInfo{SmartApproval: true}) {
		t.Fatal("PeerInfo with SmartApproval=true must advertise support")
	}

	// Unknown peer enum must always normalize to PermissionAsk (fail closed).
	unknown := protocol.Permission("future_unattended")
	if got := NormalizePeerPermission(unknown); got != protocol.PermissionAsk {
		t.Fatalf("NormalizePeerPermission(unknown) = %q, want %q", got, protocol.PermissionAsk)
	}
	if got := NegotiatePermissionForPeer(unknown, true); got != protocol.PermissionAsk {
		t.Fatalf("NegotiatePermissionForPeer(unknown, true) = %q, want %q", got, protocol.PermissionAsk)
	}
	if got := NegotiatePermissionForPeer(unknown, false); got != protocol.PermissionAsk {
		t.Fatalf("NegotiatePermissionForPeer(unknown, false) = %q, want %q", got, protocol.PermissionAsk)
	}

	// Smart permission downgrades cleanly for older/Smart-disabled peers.
	if got := NegotiatePermissionForPeer(protocol.PermissionSmart, false); got != protocol.PermissionAsk {
		t.Fatalf("NegotiatePermissionForPeer(smart, false) = %q, want %q", got, protocol.PermissionAsk)
	}
	if got := NegotiatePermissionForPeer(protocol.PermissionSmart, true); got != protocol.PermissionSmart {
		t.Fatalf("NegotiatePermissionForPeer(smart, true) = %q, want %q", got, protocol.PermissionSmart)
	}
	if got := NegotiatePermissionForPeer(protocol.PermissionProject, false); got != protocol.PermissionProject {
		t.Fatalf("NegotiatePermissionForPeer(project, false) = %q, want %q", got, protocol.PermissionProject)
	}

	// Command validation rejects unknown enums and rejects Smart for unsupported peers.
	var fault *protocol.Fault
	if err := ValidatePermissionForPeer(unknown, true); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodeInvalidRequest {
		t.Fatalf("ValidatePermissionForPeer(unknown) = %v, want invalid_request", err)
	}
	fault = nil
	if err := ValidatePermissionForPeer(protocol.PermissionSmart, false); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodeConflict {
		t.Fatalf("ValidatePermissionForPeer(smart, false) = %v, want conflict", err)
	}
	if err := ValidatePermissionForPeer(protocol.PermissionSmart, true); err != nil {
		t.Fatalf("ValidatePermissionForPeer(smart, true) failed: %v", err)
	}
	if err := ValidatePermissionForPeer(protocol.PermissionAsk, false); err != nil {
		t.Fatalf("ValidatePermissionForPeer(ask, false) failed: %v", err)
	}
}

func TestEndpointSmartApprovalWireBackwardCompatibility(t *testing.T) {
	t.Parallel()

	// Default (Smart disabled) omits smart_approval on the wire so older peers
	// never see an unexpected field.
	protoVer := uint16(protocol.VERSION)
	hasNode := true
	disabled := wire.Endpoint{Protocol: &protoVer, Execution: true, Platform: "linux", HasNode: &hasNode}
	encoded, err := json.Marshal(disabled)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "smart_approval") {
		t.Fatalf("disabled endpoint unexpectedly serialized smart_approval: %s", encoded)
	}

	// Older peer payload without smart_approval decodes cleanly as false.
	var decoded wire.Endpoint
	if err := protocol.DecodeAs(protocol.PeerData, encoded, &decoded); err != nil {
		t.Fatalf("legacy endpoint decode failed: %v", err)
	}
	if decoded.SmartApproval {
		t.Fatal("legacy endpoint without smart_approval decoded as true")
	}

	// Newer peer advertising smart_approval=true round-trips cleanly.
	enabled := disabled
	enabled.SmartApproval = true
	encodedEnabled, err := json.Marshal(enabled)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encodedEnabled), `"smart_approval":true`) {
		t.Fatalf("enabled endpoint missing smart_approval: %s", encodedEnabled)
	}
	var decodedEnabled wire.Endpoint
	if err := protocol.DecodeAs(protocol.PeerData, encodedEnabled, &decodedEnabled); err != nil {
		t.Fatalf("enabled endpoint decode failed: %v", err)
	}
	if !decodedEnabled.SmartApproval {
		t.Fatal("enabled endpoint lost SmartApproval flag")
	}
}
