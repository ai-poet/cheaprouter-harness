package protocol

import (
	"encoding/json"
	"testing"
)

func TestIncidentDiagnosticsCommandWireAlias(t *testing.T) {
	t.Parallel()
	const ref = "e11525db-c4b2-45ff-9b82-ff23c41f1b15"
	cmd := Command{Kind: "send_diagnostics", Data: IncidentDiagnostics{ReportRef: ref}}
	wire, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Kind string              `json:"kind"`
		Data IncidentDiagnostics `json:"data"`
	}
	if err := json.Unmarshal(wire, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Kind != incidentDiagnosticsKind || envelope.Data.ReportRef != ref {
		t.Fatalf("encoded incident diagnostics = %s", wire)
	}
	var decoded Command
	if err := DecodeAs(PeerCommand, wire, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Kind != "send_diagnostics" {
		t.Fatalf("decoded kind = %q, want %q", decoded.Kind, "send_diagnostics")
	}
	payload, ok := decoded.Data.(*IncidentDiagnostics)
	if !ok || payload == nil || payload.ReportRef != ref {
		t.Fatalf("decoded data = %#v", decoded.Data)
	}
	plain := Command{Kind: "send_diagnostics"}
	plainWire, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	var plainEnvelope struct {
		Kind string          `json:"kind"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(plainWire, &plainEnvelope); err != nil {
		t.Fatal(err)
	}
	if plainEnvelope.Kind != "send_diagnostics" || len(plainEnvelope.Data) != 0 {
		t.Fatalf("encoded generic diagnostics = %s", plainWire)
	}
	var plainDecoded Command
	if err := DecodeAs(PeerCommand, plainWire, &plainDecoded); err != nil {
		t.Fatal(err)
	}
	if plainDecoded.Kind != "send_diagnostics" || plainDecoded.Data != nil {
		t.Fatalf("decoded generic diagnostics = %#v", plainDecoded)
	}
}

func TestDataAsValueAndPointer(t *testing.T) {
	t.Parallel()
	want := IncidentDiagnostics{ReportRef: "ref-1"}
	if got, ok := DataAs[IncidentDiagnostics](want); !ok || got != want {
		t.Fatalf("value DataAs = %+v, %v", got, ok)
	}
	if got, ok := DataAs[IncidentDiagnostics](&want); !ok || got != want {
		t.Fatalf("pointer DataAs = %+v, %v", got, ok)
	}
	var typedNil *IncidentDiagnostics
	if got, ok := DataAs[IncidentDiagnostics](typedNil); ok || got != (IncidentDiagnostics{}) {
		t.Fatalf("nil pointer DataAs = %+v, %v", got, ok)
	}
	if got, ok := DataAs[IncidentDiagnostics]("wrong"); ok || got != (IncidentDiagnostics{}) {
		t.Fatalf("wrong type DataAs = %+v, %v", got, ok)
	}
}
