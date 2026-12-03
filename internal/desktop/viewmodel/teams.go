package viewmodel

import "github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"

// Role is a subagent profile projected for the accepted settings editor.
type Role struct {
	ID, Key, Name, Description string
	Revision                   uint64
	Model, Effort              string
	// Features are the model's feature options the role sets (as speed:
	// fast): nil follows the lead, and a feature absent from a non-nil
	// map is off.
	Features              map[string]string
	ReadOnly              bool
	ConfigurationReadOnly bool
	DelegationPreset      bool
	Instructions          string
	// Avatar is a portrait ID or legacy seed; "" uses the role identity.
	Avatar string
}

// Team keeps its stored revision with the editable presentation fields.
type Team struct {
	ID, Key, Name, Description string
	Revision                   uint64
	ConfigurationReadOnly      bool
	Members                    []string
	LeadRole                   string
	MemberModels               map[string]TeamMemberModel
	// Lead is the team model ID, not the lead member's identity.
	Lead, Effort, Instructions string
	// Features are the lead model's feature options, as Role.Features;
	// nil follows the conversation.
	Features map[string]string
	// Avatar is the identifier of the team's picture (icons.TeamAvatar);
	// "" shows the one its ID picks.
	Avatar string
}

// TeamMemberModel overrides a Bot's catalog model for this team. Settings
// encodes inheritance as an absent entry (model) or a nil map (features).
type TeamMemberModel = composer.MemberModelDraft[string]
