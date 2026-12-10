package protocol

import "encoding/json"

// StartProjectTaskInput identifies work and its executor. The local board
// requires an existing project card and revision and one Bot or Team. Task,
// when supplied, must match the card's stable ID.
type StartProjectTaskInput struct {
	Task       *RequestID     `json:"task,omitempty"`
	Item       *uint64        `json:"item,omitempty"`
	Revision   *uint64        `json:"revision,omitempty"`
	Project    ProjectID      `json:"project,omitempty,omitzero"`
	Worktree   *WorktreeID    `json:"worktree,omitempty"`
	Team       *TeamSelection `json:"team,omitempty"`
	Role       *RoleReference `json:"role,omitempty"`
	Mode       string         `json:"mode,omitempty"`
	Permission *Permission    `json:"permission,omitempty"`
	Message    string         `json:"message,omitempty"`
	Title      string         `json:"title,omitempty"`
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

// ProjectTaskWork describes a board card and its linked Node execution.
type ProjectTaskWork struct {
	ID                 RequestID                 `json:"id,omitempty,omitzero"`
	Project            ProjectID                 `json:"project,omitempty,omitzero"`
	Worktree           WorktreeID                `json:"worktree,omitempty,omitzero"`
	BoardItem          uint64                    `json:"board_item,omitempty"`
	BoardRevision      uint64                    `json:"board_revision,omitempty"`
	Team               *TeamSelection            `json:"team,omitempty"`
	Role               *RoleReference            `json:"role,omitempty"`
	Owner              ProjectTaskOwnerSelection `json:"owner,omitzero"`
	Mode               WorkMode                  `json:"mode,omitempty"`
	Permission         Permission                `json:"permission,omitempty"`
	Title              string                    `json:"title,omitempty"`
	Message            string                    `json:"message,omitempty"`
	AcceptanceCriteria []string                  `json:"acceptance_criteria,omitempty"`
	Source             *SessionID                `json:"source_session,omitempty"`
	SourceTurn         *TurnID                   `json:"source_turn,omitempty"`
	Session            *SessionID                `json:"session,omitempty"`
	Turn               *TurnID                   `json:"turn,omitempty"`
	State              ProjectTaskWorkState      `json:"state,omitempty"`
	Detail             string                    `json:"detail,omitempty"`
	Revision           uint64                    `json:"revision,omitempty"`
	CreatedAt          int64                     `json:"created_at,omitempty"`
	UpdatedAt          int64                     `json:"updated_at,omitempty"`
}

type ProjectTaskOwnerChoice struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
}

type ProjectTaskBoardView struct {
	Items      []ProjectTaskWork        `json:"items"`
	Teams      []ProjectTaskOwnerChoice `json:"teams"`
	Roles      []ProjectTaskOwnerChoice `json:"roles"`
	NextBefore *string                  `json:"next_before,omitempty"`
}

type EventProjectTaskWorkChangedPayload struct {
	Project ProjectID `json:"project"`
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

// TurnOrigin records Node-owned task policy provenance on a turn run.
// TaskPermission is stamped by Node, never taken from caller input.
type TurnOrigin struct {
	Module         string            `json:"module,omitempty"`
	Label          string            `json:"label,omitempty"`
	Locales        map[string]string `json:"locales,omitempty"`
	TaskPermission Permission        `json:"task_permission,omitempty"`
}

func DefaultTurnOrigin() TurnOrigin {
	return TurnOrigin{}
}

func (value *TurnOrigin) UnmarshalJSON(data []byte) error { return Decode(data, value) }

func (value *TurnOrigin) DecodeJSON(decoder *Decoder) error {
	type plain TurnOrigin
	decoded := plain{}
	if err := decoder.Object(&decoded, nil, false); err != nil {
		return err
	}
	*value = TurnOrigin(decoded)
	return nil
}

func (value TurnOrigin) MarshalJSON() ([]byte, error) {
	type plain TurnOrigin
	encoded := plain(value)
	return json.Marshal(encoded)
}

// ProjectTaskPermissionAllowed reports whether a task policy may run under
// requested given the session or card ceiling. A policy can restrict, never
// elevate, and unknown permission values always fail closed.
func ProjectTaskPermissionAllowed(ceiling, requested Permission) bool {
	switch ceiling {
	case PermissionFull:
		return requested == PermissionFull || requested == PermissionProject || requested == PermissionAsk
	case PermissionProject:
		return requested == PermissionProject || requested == PermissionAsk
	case PermissionAsk:
		return requested == PermissionAsk
	default:
		return false
	}
}
