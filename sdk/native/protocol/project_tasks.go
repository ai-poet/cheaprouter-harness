// Package protocol exposes native Node protocol contracts for product code.
package protocol

import "github.com/ai-poet/cheaprouter-harness/internal/protocol"

type (
	StartProjectTaskInput              = protocol.StartProjectTaskInput
	ProjectTaskOwnerSelection          = protocol.ProjectTaskOwnerSelection
	CreateProjectTodoInput             = protocol.CreateProjectTodoInput
	AssignProjectTaskOwnerInput        = protocol.AssignProjectTaskOwnerInput
	ReadProjectTaskInput               = protocol.ReadProjectTaskInput
	ProjectTaskWork                    = protocol.ProjectTaskWork
	ProjectTaskWorkState               = protocol.ProjectTaskWorkState
	ProjectTaskProposal                = protocol.ProjectTaskProposal
	ProjectTaskOwnerChoice             = protocol.ProjectTaskOwnerChoice
	ProjectTaskBoardView               = protocol.ProjectTaskBoardView
	EventProjectTaskWorkChangedPayload = protocol.EventProjectTaskWorkChangedPayload
)

const (
	ProjectTaskWorkTodo       = protocol.ProjectTaskWorkTodo
	ProjectTaskWorkQueued     = protocol.ProjectTaskWorkQueued
	ProjectTaskWorkInProgress = protocol.ProjectTaskWorkInProgress
	ProjectTaskWorkNeedsInput = protocol.ProjectTaskWorkNeedsInput
	ProjectTaskWorkSubmitted  = protocol.ProjectTaskWorkSubmitted
	ProjectTaskWorkFailed     = protocol.ProjectTaskWorkFailed
)
