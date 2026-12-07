package protocol

const (
	ConversationSpeakerUser   = "user"
	ConversationSpeakerBot    = "bot"
	ConversationSpeakerSystem = "system"
)

// ConversationSpeaker is assigned by the Node, never accepted as authored
// conversation input. Names and portraits describe the actor at admission.
type ConversationSpeaker struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Portrait string `json:"portrait,omitempty"`
}

// InputReadOnly applies the notice guard to visible system participant input
// as well as to legacy background notices, whose input stays model-only.
func (run ConversationRun) InputReadOnly() bool {
	return run.Notice || run.InputSpeaker != nil && run.InputSpeaker.Kind != ConversationSpeakerUser
}
