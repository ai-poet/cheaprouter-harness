package live

import (
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

// Settings › General › Diagnostics: the identity reset and the diagnostics
// report. Both share the switches' pending state, so one telemetry request
// runs at a time.

// telemetryOutcome is the toast of a reset or a diagnostics report.
func telemetryOutcome(err error, diagnostics bool) (kit.Outcome, string) {
	switch code := faultCode(err); {
	case err == nil && diagnostics:
		return kit.Done, "telemetry_diagnostics_sent"
	case err == nil:
		return kit.Done, "telemetry_reset"
	case diagnostics:
		// Nothing durable was written: the report was sent or it was not.
		return kit.Failed, "telemetry_diagnostics_failed"
	case code == protocol.ErrorCodeRevisionConflict || code == protocol.ErrorCodeConflict:
		return kit.Conflict, "telemetry_conflict"
	case code == protocol.ErrorCodeOutcomeUnknown:
		return kit.Uncertain, "telemetry_unknown"
	}
	return kit.Failed, "telemetry_failed"
}

func (r *Runtime) clearRecentDiagnostic() {
	if r == nil {
		return
	}
	root := r.localRuntime()
	root.recentDiagnosticOwner = nil
	if root.App != nil && root.App.Settings != nil {
		root.App.Settings.RecentDiagnostic = nil
	}
}

func (r *Runtime) diagnosticOwner(err error) *Runtime {
	if r != nil && r.parent != nil && client.DeliveredCommand(err) == "create_session_at" {
		return r.parent
	}
	return r
}

func (r *Runtime) diagnosticValid(controller *client.Client, target protocol.NodeID) bool {
	if r == nil || r.App == nil || r.App.Settings == nil || controller == nil {
		return false
	}
	if !r.App.Settings.Telemetry.Saved.Errors {
		return false
	}
	if r.isClosed() || r.controller != controller || controller.Target() != target {
		return false
	}
	if r.ctx != nil && r.ctx.Err() != nil {
		return false
	}
	root := r.localRuntime()
	if root != r {
		if root.isClosed() || root.App != r.App || root.controller == nil || root.controller.Target() == target {
			return false
		}
		if root.ctx != nil && root.ctx.Err() != nil {
			return false
		}
	}
	return root.runtimeFor(target.String()) == r
}

func (r *Runtime) resetTelemetry() {
	if r == nil || r.App == nil || r.App.Settings == nil || r.controller == nil || r.isClosed() || r.localRuntime().isClosed() {
		return
	}
	m := &r.App.Settings.Telemetry
	if m.Pending {
		return
	}
	m.Pending = true
	r.App.Settings.SetBusy(settings.BusyTelemetry, true)
	command := protocol.Command{Kind: "reset_telemetry_identity", Data: protocol.CommandResetTelemetryIdentityPayload{ExpectedRevision: m.Revision}}
	if !r.tryExecute(command, func(c *ui.Context, output protocol.Output, err error) {
		m.Pending = false
		r.App.Settings.SetBusy(settings.BusyTelemetry, false)
		outcome, key := telemetryOutcome(err, false)
		kit.Toast(c, outcome, i18n.T(c, key))
		if value, valid := detail[protocol.TelemetrySettings](output.Data); err == nil && valid && output.Kind == "telemetry_settings" {
			m.Revision = value.Revision
			r.clearRecentDiagnostic()
		}
	}) {
		m.Pending = false
		r.App.Settings.SetBusy(settings.BusyTelemetry, false)
	}
}

// Keep a single explicit action bound to the displayed failure, not a mutable
// "latest" lookup that might switch incidents while the user clicks.
func (r *Runtime) rememberDiagnostic(err error) {
	if err == nil || client.DeliveredCommand(err) == "send_diagnostics" {
		return
	}
	owner := r.diagnosticOwner(err)
	ref := kit.IncidentReference(err)
	if ref == "" || owner == nil || owner.controller == nil {
		return
	}
	controller := owner.controller
	target := controller.Target()
	if !owner.diagnosticValid(controller, target) {
		return
	}
	at := time.Now()
	owner.localRuntime().recentDiagnosticOwner = owner
	owner.App.Settings.RecentDiagnostic = func() (time.Time, func()) {
		if time.Since(at) >= 15*time.Minute || !owner.diagnosticValid(controller, target) {
			return time.Time{}, nil
		}
		return at, func() {
			if time.Since(at) >= 15*time.Minute || !owner.diagnosticValid(controller, target) {
				return
			}
			owner.sendDiagnostic(&protocol.IncidentDiagnostics{ReportRef: ref})
		}
	}
}

func (r *Runtime) sendDiagnostics() {
	r.sendDiagnostic(nil)
}

func (r *Runtime) sendDiagnostic(selected *protocol.IncidentDiagnostics) {
	if r == nil || r.App == nil || r.App.Settings == nil || r.controller == nil || r.isClosed() || r.localRuntime().isClosed() {
		return
	}
	if selected != nil && !r.App.Settings.Telemetry.Saved.Errors {
		return
	}
	m := &r.App.Settings.Telemetry
	if m.Pending {
		return
	}
	m.Pending = true
	r.App.Settings.SetBusy(settings.BusyDiagnostics, true)
	command := protocol.Command{Kind: "send_diagnostics"}
	if selected != nil {
		command.Data = selected
	}
	if !r.tryExecute(command, func(c *ui.Context, output protocol.Output, err error) {
		m.Pending = false
		r.App.Settings.SetBusy(settings.BusyDiagnostics, false)
		if err == nil && output.Kind != "diagnostics_sent" {
			err = &protocol.Fault{Code: protocol.ErrorCodeInternal, Message: "unexpected diagnostics response"}
		}
		outcome, key := telemetryOutcome(err, true)
		kit.Toast(c, outcome, i18n.T(c, key))
	}) {
		m.Pending = false
		r.App.Settings.SetBusy(settings.BusyDiagnostics, false)
	}
}
