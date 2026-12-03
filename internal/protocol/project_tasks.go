package protocol

import "encoding/json"

// StartProjectTaskInput identifies the work and an optional, revision-bound recipient.
// Controllers supply a stable Task ID. A Bot can omit it to use the approved
// request ID.
type StartProjectTaskInput struct {
	Task     *RequestID     `json:"task,omitempty"`
	Item     *uint64        `json:"item,omitempty"`
	Revision *uint64        `json:"revision,omitempty"`
	Project  ProjectID      `json:"project,omitempty,omitzero"`
	Worktree *WorktreeID    `json:"worktree,omitempty"`
	Team     *TeamSelection `json:"team,omitempty"`
	Role     *RoleReference `json:"role,omitempty"`
	Message  string         `json:"message,omitempty"`
	Title    string         `json:"title,omitempty"`
}

// ProjectTaskOwnerSelection identifies a card's primary owner, not an executor.
// Human denotes the local user. Team and role references are revision-bound.
type ProjectTaskOwnerSelection struct {
	Team  *TeamSelection `json:"team,omitempty"`
	Role  *RoleReference `json:"role,omitempty"`
	Human bool           `json:"human,omitempty"`
}

// CreateProjectTodoInput records a card in a specific project without starting work.
type CreateProjectTodoInput struct {
	Project            ProjectID      `json:"project,omitempty,omitzero"`
	Title              string         `json:"title,omitempty"`
	Message            string         `json:"message,omitempty"`
	AcceptanceCriteria []string       `json:"acceptance_criteria,omitempty"`
	Team               *TeamSelection `json:"team,omitempty"`
	Role               *RoleReference `json:"role,omitempty"`
	Human              bool           `json:"human,omitempty"`
}

func (input CreateProjectTodoInput) OwnerSelection() ProjectTaskOwnerSelection {
	return ProjectTaskOwnerSelection{Team: input.Team, Role: input.Role, Human: input.Human}
}

// AssignProjectTaskOwnerInput changes just the owner of an existing card.
type AssignProjectTaskOwnerInput struct {
	Project  ProjectID      `json:"project,omitempty,omitzero"`
	Item     uint64         `json:"item,omitempty"`
	Revision uint64         `json:"revision,omitempty"`
	Team     *TeamSelection `json:"team,omitempty"`
	Role     *RoleReference `json:"role,omitempty"`
	Human    bool           `json:"human,omitempty"`
}

func (input AssignProjectTaskOwnerInput) OwnerSelection() ProjectTaskOwnerSelection {
	return ProjectTaskOwnerSelection{Team: input.Team, Role: input.Role, Human: input.Human}
}

type ProjectTaskWorkState string

const (
	ProjectTaskWorkTodo       ProjectTaskWorkState = "todo"
	ProjectTaskWorkQueued     ProjectTaskWorkState = "queued"
	ProjectTaskWorkInProgress ProjectTaskWorkState = "in_progress"
	ProjectTaskWorkNeedsInput ProjectTaskWorkState = "needs_input"
	ProjectTaskWorkSubmitted  ProjectTaskWorkState = "submitted"
	ProjectTaskWorkFailed     ProjectTaskWorkState = "failed"
)

func (value ProjectTaskWorkState) Valid() bool {
	switch value {
	case ProjectTaskWorkTodo, ProjectTaskWorkQueued, ProjectTaskWorkInProgress,
		ProjectTaskWorkNeedsInput, ProjectTaskWorkSubmitted, ProjectTaskWorkFailed:
		return true
	default:
		return false
	}
}

func (value ProjectTaskWorkState) MarshalJSON() ([]byte, error) { return marshalEnum(value) }

func (value *ProjectTaskWorkState) UnmarshalJSON(data []byte) error {
	return DecodeValue(data, value)
}

func (value *ProjectTaskWorkState) DecodeJSON(decoder *Decoder) error {
	decoded, err := decoder.String()
	if err != nil {
		return err
	}
	state := ProjectTaskWorkState(decoded)
	if state.Valid() {
		*value = state
		return nil
	}
	return settleEnum(decoder.tolerance, value, decoded)
}

func (value ProjectTaskWorkState) MarshalText() ([]byte, error) {
	if _, err := value.MarshalJSON(); err != nil {
		return nil, err
	}
	return []byte(value), nil
}

func (value *ProjectTaskWorkState) UnmarshalText(data []byte) error {
	encoded, err := json.Marshal(string(data))
	if err != nil {
		return err
	}
	return value.UnmarshalJSON(encoded)
}

// ProjectTaskWork describes a Node-owned execution for the board. Its work
// state is not the outcome of a conversation turn.
type ProjectTaskWork struct {
	ID            RequestID            `json:"id,omitempty,omitzero"`
	Project       ProjectID            `json:"project,omitempty,omitzero"`
	Worktree      WorktreeID           `json:"worktree,omitempty,omitzero"`
	BoardItem     uint64               `json:"board_item,omitempty"`
	BoardRevision uint64               `json:"board_revision,omitempty"`
	Team          *TeamSelection       `json:"team,omitempty"`
	Role          *RoleReference       `json:"role,omitempty"`
	Title         string               `json:"title,omitempty"`
	Message       string               `json:"message,omitempty"`
	Source        *SessionID           `json:"source_session,omitempty"`
	SourceTurn    *TurnID              `json:"source_turn,omitempty"`
	Session       *SessionID           `json:"session,omitempty"`
	Turn          *TurnID              `json:"turn,omitempty"`
	State         ProjectTaskWorkState `json:"state,omitempty"`
	Detail        string               `json:"detail,omitempty"`
	Revision      uint64               `json:"revision,omitempty"`
	CreatedAt     int64                `json:"created_at,omitempty"`
	UpdatedAt     int64                `json:"updated_at,omitempty"`
}

type ReadProjectTaskInput struct {
	Session *SessionID `json:"session,omitempty"`
	Task    *RequestID `json:"task,omitempty"`
	Work    bool       `json:"work,omitempty"`
	Project *ProjectID `json:"project,omitempty"`
	Item    *uint64    `json:"item,omitempty"`
	Before  *string    `json:"before,omitempty"`
	Limit   *uint16    `json:"limit,omitempty"`
}

// ProjectTaskProposal is the owner-visible summary of a pending project task approval.
type ProjectTaskProposal struct {
	Project   ProjectID  `json:"project,omitempty,omitzero"`
	Session   SessionID  `json:"session,omitempty,omitzero"`
	Approval  ApprovalID `json:"approval,omitempty,omitzero"`
	Title     string     `json:"title,omitempty"`
	CreatedAt int64      `json:"created_at,omitempty"`
}
