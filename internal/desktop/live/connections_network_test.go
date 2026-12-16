package live

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestConnectionNetworkRecoveryIncident(t *testing.T) {
	const ref = "e11525db-c4b2-45ff-9b82-ff23c41f1b15"
	failure := protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: "storage failure"}
	for _, tc := range []struct {
		name      string
		delivered protocol.ErrorCode
		stored    *protocol.Fault
		wantRef   string
	}{
		{"confirmed", failure.Code, &failure, ref},
		{"conflict", failure.Code, &protocol.Fault{Code: protocol.ErrorCodeRevisionConflict}, ""},
		{"other_unavailable", failure.Code, &protocol.Fault{Code: failure.Code, Message: "another failure"}, ""},
		{"other_report", failure.Code, &protocol.Fault{Code: failure.Code, Message: failure.Message, ReportRef: "11111111-2222-4333-8444-555555555555"}, ""},
		{"network_refusal", failure.Code, &protocol.Fault{Code: failure.Code, Message: failure.Message, Details: &protocol.FaultDetails{Kind: "network"}}, ""},
		{"pending", failure.Code, nil, ""},
		{"unknown_pending", protocol.ErrorCodeOutcomeUnknown, nil, ""},
		{"unknown_resolved", protocol.ErrorCodeOutcomeUnknown, &failure, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := protocol.NodeID{1}
			handler := &telemetryTestHandler{}
			controller := client.New(link.NewLocal(node, node, handler))
			r := &Runtime{controller: controller}
			selected := protocol.NetworkSelection{Kind: "iroh"}
			request := controller.Prepare(protocol.Command{Kind: "save_network_settings", Data: protocol.CommandSaveNetworkSettingsPayload{Selection: selected}})
			change := &connectionNetworkChange{controller: controller, selected: selected, request: request}
			handler.reply = func(req protocol.Request) (protocol.Output, error) {
				if req.Command.Kind == "save_network_settings" {
					return protocol.Output{}, &protocol.Fault{Code: tc.delivered, Message: failure.Message, ReportRef: ref, ReportOwned: true, ReportIncident: true}
				}
				query, ok := detail[protocol.CommandInspectRequestPayload](req.Command.Data)
				if req.Command.Kind != "inspect_request" || !ok || query.ID != request.ID {
					t.Fatalf("expected inspection of the original request, got %+v", req)
				}
				outcome := protocol.RequestOutcome{Kind: "admitted"}
				if tc.stored != nil {
					outcome = protocol.RequestOutcome{Kind: "completed", Data: protocol.Result[protocol.Output, protocol.Fault]{Err: tc.stored}}
				}
				return protocol.Output{Kind: "request_outcome", Data: protocol.OutputRequestOutcomePayload{ID: request.ID, Outcome: outcome}}, nil
			}
			_, err := r.applyConnectionNetwork(t.Context(), change, false)
			want := protocol.ErrorCodeOutcomeUnknown
			if tc.stored != nil {
				want = tc.stored.Code
			}
			if len(handler.requests) != 2 || handler.requests[0].ID != request.ID || handler.requests[1].Command.Kind != "inspect_request" {
				t.Fatalf("expected one save and one inspection, got %+v", handler.requests)
			}
			if got := kit.IncidentReference(err); faultCode(err) != want || got != tc.wantRef {
				t.Fatalf("fault %v, incident %q; want %s, %q", err, got, want, tc.wantRef)
			}
		})
	}
}

// A network change the Node has no record of is decided by the settings the
// Node holds, so the editor never waits on an answer that cannot come.
func TestSettleConnectionNetwork(t *testing.T) {
	selected := protocol.NetworkSelection{Kind: "custom", Data: protocol.NetworkSelectionCustomPayload{Relays: []string{"https://relay.example"}}}
	previous := protocol.NetworkSelection{Kind: "iroh"}
	for _, row := range []struct {
		name            string
		stored, running *protocol.NetworkSelection
		code            protocol.ErrorCode
	}{
		{"in_effect", &selected, &selected, ""},
		{"not_applied", &previous, &previous, protocol.ErrorCodeInternal},
		{"never_selected", nil, nil, protocol.ErrorCodeInternal},
		{"running_only", &previous, &selected, protocol.ErrorCodeRevisionConflict},
		{"stored_only", &selected, &previous, protocol.ErrorCodeRevisionConflict},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := settleConnectionNetwork(protocol.NetworkSettings{Selection: row.stored, Effective: row.running}, selected)
			if row.code == "" {
				if err != nil {
					t.Fatalf("change in effect was reported as %v", err)
				}
				return
			}
			if faultCode(err) != row.code {
				t.Fatalf("fault = %v, want %s", err, row.code)
			}
			if faultCode(err) == protocol.ErrorCodeOutcomeUnknown {
				t.Fatal("a decided change must release the editor")
			}
		})
	}
}
