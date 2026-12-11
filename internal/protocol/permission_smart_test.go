package protocol

import (
	"encoding/json"
	"testing"
)

func TestPermissionSmartWireAndTolerance(t *testing.T) {
	t.Parallel()

	// PermissionSmart is a known enum and round-trips across all decode profiles.
	if !PermissionSmart.Known() {
		t.Fatal("PermissionSmart must be Known()")
	}
	if PermissionSmart.Effective() != PermissionSmart {
		t.Fatalf("PermissionSmart.Effective() = %q, want %q", PermissionSmart.Effective(), PermissionSmart)
	}
	raw, err := json.Marshal(PermissionSmart)
	if err != nil || string(raw) != `"smart"` {
		t.Fatalf("Marshal(PermissionSmart) = %q, %v", raw, err)
	}
	for _, profile := range []struct {
		name   string
		decode func([]byte, any) error
	}{
		{"authored", func(b []byte, dst any) error { return json.Unmarshal(b, dst) }},
		{"peer_command", func(b []byte, dst any) error { return DecodeAs(PeerCommand, b, dst) }},
		{"peer_data", func(b []byte, dst any) error { return DecodeAs(PeerData, b, dst) }},
	} {
		var got Permission
		if err := profile.decode(raw, &got); err != nil {
			t.Fatalf("%s decode smart failed: %v", profile.name, err)
		}
		if got != PermissionSmart {
			t.Fatalf("%s decode smart = %q, want %q", profile.name, got, PermissionSmart)
		}
	}

	// Unknown future enums must be rejected in Authored/PeerCommand, retained
	// under PeerData, and NEVER fall back to elevated privilege.
	future := []byte(`"future_auto"`)
	var authored Permission
	if err := json.Unmarshal(future, &authored); err == nil {
		t.Fatal("Authored accepted unknown permission enum")
	}
	var peerCmd Permission
	if err := DecodeAs(PeerCommand, future, &peerCmd); err == nil {
		t.Fatal("PeerCommand accepted unknown permission enum")
	}
	var peerData Permission
	if err := DecodeAs(PeerData, future, &peerData); err != nil {
		t.Fatalf("PeerData rejected unknown permission enum: %v", err)
	}
	if peerData != Permission("future_auto") {
		t.Fatalf("PeerData value = %q, want future_auto", peerData)
	}
	if peerData.Known() {
		t.Fatal("unknown enum reported Known() == true")
	}
	if got := peerData.Effective(); got != PermissionAsk {
		t.Fatalf("unknown enum Effective() = %q, want %q (must never escalate)", got, PermissionAsk)
	}
	if _, ok := peerData.Rank(); ok {
		t.Fatal("unknown enum reported valid Rank()")
	}
	if peerData.Allows(PermissionAsk) || PermissionFull.Allows(peerData) {
		t.Fatal("unknown enum must fail closed in Allows()")
	}
}

func TestPermissionOrderingAndTaskCeiling(t *testing.T) {
	t.Parallel()
	ordered := []Permission{PermissionAsk, PermissionProject, PermissionSmart, PermissionFull}
	for i, ceiling := range ordered {
		for j, requested := range ordered {
			want := j <= i
			if got := ceiling.Allows(requested); got != want {
				t.Errorf("%s.Allows(%s) = %v, want %v", ceiling, requested, got, want)
			}
			if got := ProjectTaskPermissionAllowed(ceiling, requested); got != want {
				t.Errorf("ProjectTaskPermissionAllowed(%s, %s) = %v, want %v", ceiling, requested, got, want)
			}
		}
	}
}
