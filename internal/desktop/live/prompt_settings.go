package live

import (
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type promptSettingsState struct {
	model     settings.Stored[settings.PromptSettings]
	saved     protocol.ConversationSuggestionSettings
	known     bool
	readAt    promptSettingsRead
	uncertain *protocol.ConversationSuggestionSettings
}

type promptSettingsRead struct{ observation, revision uint64 }

// Prompt settings belong to the local controller even when a conversation
// executes on a connected host.
func (r *Runtime) promptSettingsFrame() {
	m, state := r.App.Settings, &r.promptSettings
	m.Prompts, m.SavePrompts, m.RetryPrompts = &state.model, nil, nil
	if !r.showsSettings() || !r.controller.Connected() {
		return
	}
	if state.uncertain != nil {
		m.RetryPrompts = func() { r.savePromptSettings(*state.uncertain) }
		return
	}
	at := promptSettingsRead{r.controller.ObservationGeneration(), r.snapshot().SuggestionSettingsRevision}
	if at.observation != 0 && (at.observation != state.readAt.observation || at.revision > state.readAt.revision) && !state.model.Pending {
		r.readPromptSettings(at)
	}
	if state.known {
		m.SavePrompts = func(enabledOnly bool) {
			value := state.saved
			value.Enabled = state.model.Draft.Enabled
			if !enabledOnly {
				value.PinnedStarters = strings.Split(state.model.Draft.Starters, "\n")
			}
			r.savePromptSettings(value)
		}
	}
}

func (r *Runtime) readPromptSettings(at promptSettingsRead) {
	state := &r.promptSettings
	state.readAt, state.model.Pending = at, true
	r.execute(protocol.Command{Kind: "read_suggestion_settings"}, func(_ *ui.Context, out protocol.Output, err error) {
		state.model.Pending = false
		if err != nil || at.observation != r.controller.ObservationGeneration() {
			return
		}
		if value, ok := detail[protocol.ConversationSuggestionSettings](out.Data); ok {
			state.accept(value, state.model.Saved)
		}
	})
}

func (r *Runtime) savePromptSettings(input protocol.ConversationSuggestionSettings) {
	state := &r.promptSettings
	if state.model.Pending {
		return
	}
	state.model.Pending = true
	submitted := promptChoice(input)
	r.execute(protocol.Command{Kind: "save_suggestion_settings", Data: input}, func(c *ui.Context, out protocol.Output, err error) {
		state.model.Pending, state.uncertain = false, nil
		if err != nil {
			if client.Retained(err) {
				state.uncertain = &input
			} else if code := faultCode(err); code == protocol.ErrorCodeRevisionConflict || code == protocol.ErrorCodeConflict || code == protocol.ErrorCodeOutcomeUnknown {
				state.readAt = promptSettingsRead{}
			}
			r.reportKeys(c, err, "suggestion_settings_failed", "suggestion_settings_conflict", "suggestion_settings_unknown")
			return
		}
		if value, ok := detail[protocol.ConversationSuggestionSettings](out.Data); ok {
			state.accept(value, submitted)
		}
	})
}

func promptChoice(value protocol.ConversationSuggestionSettings) settings.PromptSettings {
	return settings.PromptSettings{Enabled: value.Enabled, Starters: strings.Join(value.PinnedStarters, "\n")}
}

func (s *promptSettingsState) accept(value protocol.ConversationSuggestionSettings, previous settings.PromptSettings) {
	saved := promptChoice(value)
	if s.model.Draft.Enabled == previous.Enabled {
		s.model.Draft.Enabled = saved.Enabled
	}
	if s.model.Draft.Starters == previous.Starters {
		s.model.Draft.Starters = saved.Starters
	}
	s.saved, s.known = value, true
	s.model.Saved, s.model.Revision = saved, value.Revision
	s.readAt.revision = value.Revision
}
