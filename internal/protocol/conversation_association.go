// Hand-maintained v1 protocol declarations; keep them consistent with the fixtures and tolerance tests.

package protocol

import (
	"encoding/json"
	"strings"
)

const (
	DirectoryNamespace   = "sailry"
	DirectoryBot         = "bot"
	DirectoryTeam        = "team"
	DefaultTeamContactID = "default"
)

func NewBotDiscussion(id RoleID) *ConversationAssociation {
	return &ConversationAssociation{Namespace: DirectoryNamespace, Kind: DirectoryBot, ID: id.String(), Bot: &id, RequestedDirectory: DirectoryBot}
}

func NewTeamDiscussion(id TeamID) *ConversationAssociation {
	return &ConversationAssociation{Namespace: DirectoryNamespace, Kind: DirectoryTeam, ID: id.String(), Team: &id, RequestedDirectory: DirectoryTeam}
}

func NewDefaultTeamDiscussion() *ConversationAssociation {
	return &ConversationAssociation{Namespace: DirectoryNamespace, Kind: DirectoryTeam, ID: DefaultTeamContactID, RequestedDirectory: DirectoryTeam}
}

type ConversationAssociation struct {
	Namespace string  `json:"namespace"`
	Kind      string  `json:"kind"`
	ID        string  `json:"id"`
	Bot       *RoleID `json:"bot_id,omitempty"`
	Team      *TeamID `json:"team_id,omitempty"`
	// RequestedDirectory is a draft hint, not a Node-verified association.
	RequestedDirectory string `json:"directory,omitempty"`
	// Directory is bound by the Node. Only Session responses serialize it.
	Directory string `json:"-"`
}

func (value *ConversationAssociation) IsDirectoryDiscussion() bool {
	return value != nil && value.Directory != ""
}

func (value *ConversationAssociation) IsDefaultTeamDiscussion() bool {
	return value != nil && value.IsDirectoryDiscussion() && value.Directory == DirectoryTeam && value.ID == DefaultTeamContactID && value.Team == nil
}

// IsOwnerReview identifies a native review association without treating it as
// a directory contact or conferring any access to the associated review.
func (value *ConversationAssociation) IsOwnerReview() bool {
	return value != nil && value.Namespace != "" && value.Namespace != "plugin" &&
		!strings.HasPrefix(value.Namespace, "plugin:") &&
		(value.Kind == "owner_approval" || value.Kind == "owner_pre_review") &&
		strings.TrimSpace(value.ID) != "" && value.Bot == nil && value.Team == nil &&
		!value.IsDirectoryDiscussion()
}
func DefaultConversationAssociation() ConversationAssociation {
	return ConversationAssociation{
		Namespace: "",
		Kind:      "",
		ID:        "",
	}
}
func (value *ConversationAssociation) UnmarshalJSON(data []byte) error { return Decode(data, value) }
func (value *ConversationAssociation) DecodeJSON(decoder *Decoder) error {
	type plain ConversationAssociation
	decoded := plain{}
	if err := decoder.Object(&decoded, []string{"namespace", "kind", "id"}, true); err != nil {
		return err
	}
	*value = ConversationAssociation(decoded)
	return nil
}
func (value ConversationAssociation) MarshalJSON() ([]byte, error) {
	type plain ConversationAssociation
	encoded := plain(value)
	return json.Marshal(encoded)
}

type ConversationAssociationAssociatedSessions struct {
	Sessions   []Session  `json:"sessions"`
	NextBefore *SessionID `json:"next_before"`
}

func DefaultConversationAssociationAssociatedSessions() ConversationAssociationAssociatedSessions {
	return ConversationAssociationAssociatedSessions{
		Sessions:   []Session{},
		NextBefore: nil,
	}
}
func (value *ConversationAssociationAssociatedSessions) UnmarshalJSON(data []byte) error {
	type plain ConversationAssociationAssociatedSessions
	decoded := plain{}
	if err := DecodeObject(data, &decoded, []string{"sessions"}, false); err != nil {
		return err
	}
	*value = ConversationAssociationAssociatedSessions(decoded)
	return nil
}
func (value ConversationAssociationAssociatedSessions) MarshalJSON() ([]byte, error) {
	type plain ConversationAssociationAssociatedSessions
	encoded := plain(value)
	encoded.Sessions = normalizeCollections(encoded.Sessions)
	return json.Marshal(encoded)
}
