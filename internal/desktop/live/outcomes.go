package live

import (
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func (r *Runtime) reportKeys(c *ui.Context, err error, failed, conflict, unknown string) {
	r.reportKeysRetry(c, err, failed, conflict, unknown, nil)
}

// reportKeysRetry is reportKeys whose failure and uncertain toasts offer
// Retry, which runs again.
func (r *Runtime) reportKeysRetry(c *ui.Context, err error, failed, conflict, unknown string, again func()) {
	if err == nil {
		return
	}
	r.rememberDiagnostic(err)
	outcome, key := outcomeKey(err, failed, conflict, unknown)
	title := i18n.T(c, key)
	if outcome == kit.Failed && key == failed {
		if detail := safeFaultDetail(err); detail != "" {
			kit.RecoverDetail(c, outcome, title, detail, again)
			kit.RecordFailure("desktop", failed, outcome, err)
			return
		}
	}
	kit.Recover(c, outcome, title, again)
	kit.RecordFailure("desktop", failed, outcome, err)
}

// outcomeKey selects the toast for a failed action by its fault.
func outcomeKey(err error, failed, conflict, unknown string) (kit.Outcome, string) {
	outcome, key := kit.Failed, failed
	switch faultCode(err) {
	case protocol.ErrorCodeConflict, protocol.ErrorCodeRevisionConflict:
		outcome, key = kit.Conflict, conflict
	case protocol.ErrorCodeOutcomeUnknown:
		outcome, key = kit.Uncertain, unknown
	}
	if faultMessage(err) == "resource host is offline" {
		key = "resource_offline_action"
	}
	return outcome, key
}

// safeFaultDetail exposes a bounded protocol reason under a generic failure
// toast. Arbitrary local errors can contain paths or implementation details.
func safeFaultDetail(err error) string {
	message := strings.Join(strings.Fields(faultMessage(err)), " ")
	if message == "" {
		return ""
	}
	const maxRunes = 240
	if len([]rune(message)) > maxRunes {
		message = string([]rune(message)[:maxRunes-1]) + "…"
	}
	return message
}

func (r *Runtime) providerCommand(command protocol.Command, done func(protocol.Output, bool)) {
	r.execute(command, func(c *ui.Context, out protocol.Output, err error) {
		r.reportKeys(c, err, "provider_save_failed", "provider_revision_changed", "provider_save_unknown")
		if done != nil {
			done(out, err == nil)
		}
	})
}
