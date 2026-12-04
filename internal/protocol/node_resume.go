package protocol

import "encoding/json"

// NodeResumeTopic requests committed events after Cursor, or a fresh snapshot
// when the cursor is no longer usable for this user.
type NodeResumeTopic struct {
	Cursor uint64  `json:"cursor"`
	User   *UserID `json:"user,omitempty"`
}

func (value *NodeResumeTopic) UnmarshalJSON(data []byte) error {
	type plain NodeResumeTopic
	var decoded plain
	if err := DecodeObject(data, &decoded, []string{"cursor"}, false); err != nil {
		return err
	}
	*value = NodeResumeTopic(decoded)
	return nil
}

// UpdateEventsPayload carries the initial resume range. An empty batch
// confirms the subscriber is already caught up.
type UpdateEventsPayload struct {
	Events []EventEnvelope `json:"events"`
}

func (value *UpdateEventsPayload) UnmarshalJSON(data []byte) error {
	type plain UpdateEventsPayload
	var decoded plain
	if err := DecodeObject(data, &decoded, []string{"events"}, false); err != nil {
		return err
	}
	*value = UpdateEventsPayload(decoded)
	return nil
}

func (value UpdateEventsPayload) MarshalJSON() ([]byte, error) {
	type plain UpdateEventsPayload
	value.Events = normalizeCollections(value.Events)
	return json.Marshal(plain(value))
}
