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
	root.recentDiagnostic = nil
	if root.App != nil && root.App.Settings != nil {
		root.App.Settings.RecentDiagnostic = nil
		root.App.Settings.RecentDiagnosticDetail = ""
	}
}

// A read belongs to one local settings binding and one uninterrupted
// observation. Neither snapshots nor remote command results carry local consent.
type telemetryBinding struct {
	controller           *client.Client
	settings, generation uint64
}

type telemetryObservation struct {
	telemetryBinding
	revision uint64
}

func (r *Runtime) observeTelemetry() telemetryObservation {
	generation, revision := r.controller.TelemetryObservation()
	return telemetryObservation{telemetryBinding{r.controller, r.settingsGeneration, generation}, revision}
}

func (r *Runtime) followTelemetry() {
	current := r.observeTelemetry()
	if current.generation == 0 || current.telemetryBinding != r.telemetryAccepted || current.revision > r.App.Settings.Telemetry.Revision {
		if r.recentDiagnostic != nil {
			r.clearRecentDiagnostic()
		}
		if current.generation != 0 && current != r.telemetryObserved {
			r.readTelemetry()
		}
	}
}

// The Node advances Revision on every save and reset. It is the consent
// generation even if another window revoked and restored consent between reads.
func (r *Runtime) acceptTelemetry(source telemetryBinding, value protocol.TelemetrySettings) bool {
	current := r.observeTelemetry()
	if source.generation == 0 || current.telemetryBinding != source || current.revision > value.Revision {
		return false
	}

	m := &r.App.Settings.Telemetry
	saved := settings.Telemetry{Errors: value.Errors, Metrics: value.Metrics, InstallationID: value.InstallationID}
	if r.telemetryAccepted != source || m.Saved != saved || m.Revision != value.Revision || !value.Errors {
		r.clearRecentDiagnostic()
	}
	if m.Draft == m.Saved {
		m.Draft = saved
	} else {
		// Installation identity is never part of an editable draft.
		m.Draft.InstallationID = value.InstallationID
	}
	r.telemetryAccepted = source
	m.Saved, m.Revision = saved, value.Revision
	return true
}

func (r *Runtime) resetTelemetry() {
	if r == nil || r.App == nil || r.App.Settings == nil || r.controller == nil || r.parent != nil || r.isClosed() {
		return
	}
	m := &r.App.Settings.Telemetry
	if m.Pending {
		return
	}
	m.Pending = true
	r.App.Settings.SetBusy(settings.BusyTelemetry, true)
	source := r.observeTelemetry().telemetryBinding
	command := protocol.Command{Kind: "reset_telemetry_identity", Data: protocol.CommandResetTelemetryIdentityPayload{ExpectedRevision: m.Revision}}
	if !r.tryExecute(command, func(c *ui.Context, output protocol.Output, err error) {
		m.Pending = false
		r.App.Settings.SetBusy(settings.BusyTelemetry, false)
		r.rememberDiagnostic(err)
		outcome, key := telemetryOutcome(err, false)
		kit.Toast(c, outcome, i18n.T(c, key))
		if value, valid := detail[protocol.TelemetrySettings](output.Data); err == nil && valid && output.Kind == "telemetry_settings" {
			r.acceptTelemetry(source, value)
		}
	}) {
		m.Pending = false
		r.App.Settings.SetBusy(settings.BusyTelemetry, false)
	}
}

// Capture both the executing Node and local consent before a view can
// defer or suppress presentation. Only showing the failure selects it.
type incidentDiagnostic struct {
	owner       *Runtime
	controller  *client.Client
	generation  uint64
	binding     telemetryBinding
	consent     settings.Telemetry
	revision    uint64
	at          time.Time
	ref, detail string
}

func (r *Runtime) incident(err error) *incidentDiagnostic {
	if err == nil || r == nil || r.controller == nil || r.App == nil || r.App.Settings == nil || client.DeliveredCommand(err) == "send_diagnostics" {
		return nil
	}
	ref := kit.IncidentReference(err)
	if ref == "" || client.DeliveredTarget(err) != r.controller.Target() {
		return nil
	}
	m := &r.App.Settings.Telemetry
	generation, _ := r.controller.TelemetryObservation()
	return &incidentDiagnostic{owner: r, controller: r.controller, generation: generation, binding: r.localRuntime().telemetryAccepted,
		consent: m.Saved, revision: m.Revision, at: time.Now(), ref: ref, detail: "#" + ref[:8] + " " + safeFaultDetail(err)}
}

func (d *incidentDiagnostic) valid() bool {
	if d == nil || d.generation == 0 || d.binding.generation == 0 || time.Since(d.at) >= 15*time.Minute {
		return false
	}
	r := d.owner
	root := r.localRuntime()
	if r.isClosed() || root.isClosed() || r.ctx != nil && r.ctx.Err() != nil || root.ctx != nil && root.ctx.Err() != nil ||
		r.controller != d.controller || root.controller == nil || root.App != r.App || r.App == nil || r.App.Settings == nil || root.runtimeFor(d.controller.Target().String()) != r {
		return false
	}
	m := &r.App.Settings.Telemetry
	if !d.consent.Errors || !m.Draft.Errors || d.consent.InstallationID == [16]byte{} || m.Saved != d.consent || m.Revision != d.revision || root.telemetryAccepted != d.binding {
		return false
	}
	if generation, _ := d.controller.TelemetryObservation(); generation != d.generation {
		return false
	}
	current := root.observeTelemetry()
	return current.telemetryBinding == d.binding && current.revision <= d.revision
}

func (r *Runtime) rememberDiagnostic(err error) {
	r.incident(err).shown()
}

func (candidate *incidentDiagnostic) shown() {
	if !candidate.valid() {
		return
	}
	// Reopening a view must never reactivate a previously captured click.
	selection := *candidate
	d := &selection
	root := d.owner.localRuntime()
	root.recentDiagnostic = d
	root.App.Settings.RecentDiagnosticDetail = d.detail
	root.App.Settings.RecentDiagnostic = func() (time.Time, func()) {
		if root.recentDiagnostic != d || !d.valid() {
			return time.Time{}, nil
		}
		return d.at, d.send
	}
}

func (d *incidentDiagnostic) send() {
	root := d.owner.localRuntime()
	if root.recentDiagnostic != d || !d.valid() || root.App.Settings.Telemetry.Pending {
		return
	}
	// The stream can lag another administrator's committed change. Check the
	// local Node even for a remote incident, then validate the same selection
	// on the UI thread again before dispatch.
	m := root.App.Settings
	m.Telemetry.Pending = true
	m.SetBusy(settings.BusyDiagnostics, true)
	if !root.async(func() {
		output, err := d.binding.controller.Do(root.ctx, protocol.Command{Kind: "read_telemetry_settings"})
		root.enqueue(func(c *ui.Context) {
			m.Telemetry.Pending = false
			m.SetBusy(settings.BusyDiagnostics, false)
			value, ok := detail[protocol.TelemetrySettings](output.Data)
			if err != nil || !ok || output.Kind != "telemetry_settings" {
				kit.Toast(c, kit.Failed, i18n.T(c, "telemetry_diagnostics_failed"))
				return
			}
			if !root.acceptTelemetry(d.binding, value) || root.recentDiagnostic != d || !d.valid() {
				kit.Toast(c, kit.Conflict, i18n.T(c, "telemetry_conflict"))
				return
			}
			d.owner.sendDiagnostic(&protocol.IncidentDiagnostics{ReportRef: d.ref})
		})
	}) {
		m.Telemetry.Pending = false
		m.SetBusy(settings.BusyDiagnostics, false)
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
