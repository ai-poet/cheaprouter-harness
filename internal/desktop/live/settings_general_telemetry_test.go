package live

import (
	"context"
	"sync"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type telemetryTestHandler struct {
	link.Handler
	mu       sync.Mutex
	requests []protocol.Request
	reply    func(protocol.Request) (protocol.Output, error)
}

func (h *telemetryTestHandler) Dispatch(_ context.Context, _ protocol.NodeID, request protocol.Request) (link.Admission, error) {
	h.mu.Lock()
	h.requests = append(h.requests, request)
	reply := h.reply
	h.mu.Unlock()
	output, err := reply(request)
	if err != nil {
		var fault *protocol.Fault
		if f, ok := err.(*protocol.Fault); ok {
			fault = f
		}
		if fault != nil {
			completed := make(chan link.Response, 1)
			completed <- link.Response{Fault: fault}
			close(completed)
			return link.Admission{Completion: completed}, nil
		}
		return link.Admission{}, err
	}
	completed := make(chan link.Response, 1)
	completed <- link.Response{Output: output}
	close(completed)
	return link.Admission{Completion: completed}, nil
}

func TestTelemetryIncidentDiagnosticsFlow(t *testing.T) {
	const ref = "e11525db-c4b2-45ff-9b82-ff23c41f1b15"
	node := protocol.NodeID{1}
	handler := &telemetryTestHandler{}
	controller := client.New(link.NewLocal(node, node, handler))
	t.Cleanup(func() { _ = controller.Close() })

	app := shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}})
	app.Settings.Telemetry = settings.Stored[settings.Telemetry]{
		Saved:    settings.Telemetry{Errors: true},
		Draft:    settings.Telemetry{Errors: true},
		Revision: 1,
	}
	r := &Runtime{
		ctx:        t.Context(),
		controller: controller,
		App:        app,
		busy:       map[string]bool{},
		uncertain:  map[string]protocol.Request{},
	}
	tester := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		r.mu.Lock()
		queue := r.queue
		r.queue = nil
		r.mu.Unlock()
		for _, fn := range queue {
			fn(c)
		}
		ui.ToastViewportBase(c, func(ui.Element, []ui.Toast) {})
	}, 1, 1, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	pump := func() {
		r.workers.Wait()
		tester.Frame()
	}

	// Non-incident failure must not populate RecentDiagnostic.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:        protocol.ErrorCodeInternal,
			Message:     "non-incident",
			ReportRef:   ref,
			ReportOwned: true,
		}
	}
	r.execute(protocol.Command{Kind: "read_telemetry_settings"}, func(*ui.Context, protocol.Output, error) {})
	pump()
	if r.App.Settings.RecentDiagnostic != nil {
		t.Fatal("non-incident fault should not offer incident diagnostics")
	}

	// Owned incident fault populates RecentDiagnostic.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "storage transaction failed",
			ReportRef:      ref,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	r.execute(protocol.Command{Kind: "read_telemetry_settings"}, func(*ui.Context, protocol.Output, error) {})
	pump()
	if r.App.Settings.RecentDiagnostic == nil {
		t.Fatal("owned incident fault did not populate RecentDiagnostic")
	}
	at, send := r.App.Settings.RecentDiagnostic()
	if at.IsZero() || send == nil {
		t.Fatalf("RecentDiagnostic returned (%v, %v), want active callback", at, send != nil)
	}

	// Clicking incident send dispatches IncidentDiagnostics{ReportRef: ref}.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{Kind: "diagnostics_sent"}, nil
	}
	send()
	pump()

	// Ordinary sendDiagnostics still sends nil Data.
	r.sendDiagnostics()
	pump()

	handler.mu.Lock()
	if len(handler.requests) != 4 {
		t.Fatalf("dispatched %d requests, want 4", len(handler.requests))
	}
	incidentCmd := handler.requests[2].Command
	plainCmd := handler.requests[3].Command
	handler.mu.Unlock()

	incidentData, ok := protocol.DataAs[protocol.IncidentDiagnostics](incidentCmd.Data)
	if incidentCmd.Kind != "send_diagnostics" || !ok || incidentData.ReportRef != ref {
		t.Fatalf("incident command = %+v (data=%#v), want ReportRef=%q", incidentCmd, incidentCmd.Data, ref)
	}
	if plainCmd.Kind != "send_diagnostics" || plainCmd.Data != nil {
		t.Fatalf("plain send_diagnostics must keep nil Data, got %#v", plainCmd.Data)
	}

	// Resetting telemetry identity clears RecentDiagnostic.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{
			Kind: "telemetry_settings",
			Data: protocol.TelemetrySettings{Revision: 2, Errors: true},
		}, nil
	}
	r.resetTelemetry()
	pump()
	if r.App.Settings.RecentDiagnostic != nil {
		t.Fatal("resetTelemetry did not clear RecentDiagnostic")
	}

	// Turning off error telemetry via saveTelemetry also clears RecentDiagnostic.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeUnavailable,
			Message:        "helper failed",
			ReportRef:      ref,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	r.execute(protocol.Command{Kind: "read_telemetry_settings"}, func(*ui.Context, protocol.Output, error) {})
	pump()
	if r.App.Settings.RecentDiagnostic == nil {
		t.Fatal("expected RecentDiagnostic to be populated again")
	}
	r.App.Settings.Telemetry.Draft.Errors = false
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{
			Kind: "telemetry_settings",
			Data: protocol.TelemetrySettings{Revision: 3, Errors: false},
		}, nil
	}
	r.saveTelemetry()
	pump()
	if r.App.Settings.RecentDiagnostic != nil {
		t.Fatal("saveTelemetry(Errors: false) did not clear RecentDiagnostic")
	}
}
