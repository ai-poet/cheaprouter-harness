package node

import (
	"context"
	"database/sql"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func projectTaskCommand(kind string) bool {
	switch kind {
	case "list_project_task_work", "create_project_todo", "assign_project_task_owner", "start_project_task":
		return true
	default:
		return false
	}
}

func authorizeProjectTasks(ctx context.Context, db *sql.Conn, request protocol.Request) error {
	var id protocol.ProjectID
	switch input := request.Command.Data.(type) {
	case *protocol.ReadProjectTaskInput:
		if input.Project != nil {
			id = *input.Project
		}
	case *protocol.CreateProjectTodoInput:
		id = input.Project
	case *protocol.AssignProjectTaskOwnerInput:
		id = input.Project
	case *protocol.StartProjectTaskInput:
		id = input.Project
	default:
		return permissionDenied()
	}
	return store.CheckProjectTaskProject(ctx, db, id)
}

// The built-in board implements PM1's card boundary on the same transaction
// as the Node command. Dispatch can bind the card and turn atomically.
type localProjectTaskBoard struct {
	db   *sql.Conn
	task protocol.RequestID
	now  int64
}

var _ moduleapi.ProjectTaskBoard = localProjectTaskBoard{}

func (b localProjectTaskBoard) CreateTodo(ctx context.Context, scope moduleapi.ProjectTaskBoardScope, input protocol.CreateProjectTodoInput) (any, error) {
	input.Project = scope.Project
	if err := store.ValidateProjectTaskOwner(ctx, b.db, input.OwnerSelection()); err != nil {
		return nil, err
	}
	return store.CreateProjectTodo(ctx, b.db, b.task, input, b.now)
}

func (b localProjectTaskBoard) AssignOwner(ctx context.Context, scope moduleapi.ProjectTaskBoardScope, input protocol.AssignProjectTaskOwnerInput) (any, error) {
	input.Project = scope.Project
	if err := store.ValidateProjectTaskOwner(ctx, b.db, input.OwnerSelection()); err != nil {
		return nil, err
	}
	return store.AssignProjectTaskOwner(ctx, b.db, input, b.now)
}

func (b localProjectTaskBoard) ReadProject(ctx context.Context, scope moduleapi.ProjectTaskBoardScope, input protocol.ReadProjectTaskInput) (any, error) {
	input.Project = &scope.Project
	items, next, err := store.ReadProjectTaskCards(ctx, b.db, input)
	return protocol.ProjectTaskBoardView{Items: items, Teams: scope.Teams, Roles: scope.Roles, NextBefore: next}, err
}

func (b localProjectTaskBoard) CheckStart(ctx context.Context, scope moduleapi.ProjectTaskBoardScope, task protocol.RequestID) (bool, error) {
	return store.ProjectTaskExists(ctx, b.db, scope.Project, task)
}

func (node *Node) readProjectTaskBoard(ctx context.Context, db *sql.Conn, input protocol.ReadProjectTaskInput) (protocol.Output, error) {
	scope := moduleapi.ProjectTaskBoardScope{
		Node: node.ID(), ProfileDir: node.profile.Ownership.Path, Project: *input.Project,
		Teams: []moduleapi.ProjectTaskOwnerChoice{}, Roles: []moduleapi.ProjectTaskOwnerChoice{},
	}
	teams, err := store.ReadTeams(ctx, db)
	if err != nil {
		return protocol.Output{}, err
	}
	for _, team := range teams {
		if len(team.Members) != 0 {
			scope.Teams = append(scope.Teams, moduleapi.ProjectTaskOwnerChoice{ID: team.ID.String(), Name: team.Name, Revision: team.Revision})
		}
	}
	roles, err := store.ReadRoles(ctx, db)
	if err != nil {
		return protocol.Output{}, err
	}
	for _, role := range roles {
		scope.Roles = append(scope.Roles, moduleapi.ProjectTaskOwnerChoice{ID: role.ID.String(), Name: role.Name, Revision: role.Revision})
	}
	value, err := (localProjectTaskBoard{db: db}).ReadProject(ctx, scope, input)
	return protocol.Output{Kind: "project_task_board", Data: value}, err
}

func (node *Node) executeProjectTaskCommand(ctx context.Context, db *sql.Conn, caller protocol.NodeID, request protocol.Request) (protocol.Output, []protocol.Event, error) {
	now := time.Now()
	scope := moduleapi.ProjectTaskBoardScope{Node: node.ID(), ProfileDir: node.profile.Ownership.Path}
	board := localProjectTaskBoard{db: db, task: request.ID, now: now.UnixMilli()}
	var value any
	var err error
	switch input := request.Command.Data.(type) {
	case *protocol.CreateProjectTodoInput:
		scope.Project = input.Project
		value, err = board.CreateTodo(ctx, scope, *input)
	case *protocol.AssignProjectTaskOwnerInput:
		scope.Project = input.Project
		value, err = board.AssignOwner(ctx, scope, *input)
	case *protocol.StartProjectTaskInput:
		work, events, err := store.StartProjectTask(ctx, db, node.ID(), scope.ProfileDir, caller, request, now)
		return protocol.Output{Kind: "project_task_work", Data: work}, events, err
	default:
		return protocol.Output{}, nil, permissionDenied()
	}
	if err != nil {
		return protocol.Output{}, nil, err
	}
	return protocol.Output{Kind: "project_task_work", Data: value}, []protocol.Event{store.ProjectTaskChanged(scope.Project)}, nil
}
