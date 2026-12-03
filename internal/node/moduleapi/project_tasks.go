package moduleapi

import (
	"context"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// ProjectTaskBoard delegates card storage to the assembled product while Node
// retains source, project and recipient authorization. It is native-only.
type ProjectTaskBoard interface {
	CreateTodo(context.Context, ProjectTaskBoardScope, protocol.CreateProjectTodoInput) (any, error)
	AssignOwner(context.Context, ProjectTaskBoardScope, protocol.AssignProjectTaskOwnerInput) (any, error)
	ReadProject(context.Context, ProjectTaskBoardScope, protocol.ReadProjectTaskInput) (any, error)
	// CheckStart recognizes a work ID in the selected project without writing it.
	CheckStart(context.Context, ProjectTaskBoardScope, protocol.RequestID) (bool, error)
}

// ProjectTaskBoardStarter lets a Bot start an existing card by item and revision
// even if the card has no work ID, without creating a duplicate card.
type ProjectTaskBoardStarter interface {
	// CheckCardStart validates the card read-only before approval and returns any
	// reserved work ID. Node may hold its publication lock and a write
	// transaction, so this method must not call back into Node writes.
	CheckCardStart(ctx context.Context, scope ProjectTaskBoardScope, item, revision uint64, task *protocol.RequestID) (protocol.RequestID, error)
	// BindCardStart runs post-commit outside Node locks. It attaches confirmed
	// work and reports whether card state changed. Replay must succeed if the
	// card already holds work.ID, even if the card revision has advanced.
	BindCardStart(ctx context.Context, scope ProjectTaskBoardScope, item, revision uint64, work protocol.ProjectTaskWork) (bool, error)
}

// ProjectTaskBoardStartGuard fences an authorized card between preflight and
// binding. Its context is passed to BindCardStart. The guard runs inside
// admission and must never call back into Node storage.
type ProjectTaskBoardStartGuard interface {
	GuardCardStart(context.Context, ProjectTaskBoardScope, uint64) (context.Context, func(), error)
}

// ProjectTaskBoardRecorder projects a dispatched task onto the board before
// Node publishes the committed execution. The work ID is stable across retries,
// and implementations must accept already-recorded work.
type ProjectTaskBoardRecorder interface {
	RecordStartedWork(context.Context, ProjectTaskBoardScope, protocol.ProjectTaskWork) (bool, error)
}

// ProjectTaskBoardItemRecorder also returns the numeric board card ID, so tool
// callers can link the card immediately.
type ProjectTaskBoardItemRecorder interface {
	RecordStartedWorkItem(context.Context, ProjectTaskBoardScope, protocol.ProjectTaskWork) (uint64, bool, error)
}

// ProjectTaskBoardScope identifies the authorized local profile and project.
// Team and role choices are populated only when reading the board.
type ProjectTaskBoardScope struct {
	ProfileDir string
	Node       protocol.NodeID
	Project    protocol.ProjectID
	Teams      []ProjectTaskOwnerChoice
	Roles      []ProjectTaskOwnerChoice
}

type ProjectTaskOwnerChoice struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
}
