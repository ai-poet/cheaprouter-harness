package protocol

// ConversationSuggestionSettings controls model-generated follow-ups and the
// user's pinned starter prompts. Saves replace both fields at the given revision.
type ConversationSuggestionSettings struct {
	Revision       uint64   `json:"revision"`
	Enabled        bool     `json:"enabled"`
	PinnedStarters []string `json:"pinned_starters,omitempty"`
}

func DefaultConversationSuggestionSettings() ConversationSuggestionSettings {
	return ConversationSuggestionSettings{Enabled: true}
}

func (value *ConversationSuggestionSettings) UnmarshalJSON(data []byte) error {
	return Decode(data, value)
}

func (value *ConversationSuggestionSettings) DecodeJSON(decoder *Decoder) error {
	type plain ConversationSuggestionSettings
	var decoded plain
	if err := decoder.Object(&decoded, []string{"revision", "enabled"}, true); err != nil {
		return err
	}
	*value = ConversationSuggestionSettings(decoded)
	return nil
}

type EventSuggestionSettingsChangedPayload struct {
	Revision uint64 `json:"revision"`
}

func (value *EventSuggestionSettingsChangedPayload) UnmarshalJSON(data []byte) error {
	type plain EventSuggestionSettingsChangedPayload
	var decoded plain
	if err := DecodeObject(data, &decoded, []string{"revision"}, false); err != nil {
		return err
	}
	*value = EventSuggestionSettingsChangedPayload(decoded)
	return nil
}
