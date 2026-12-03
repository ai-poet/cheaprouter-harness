package client

import (
	"context"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// ProjectTaskBoardRevision tracks invalidations, not the mutable card revision.
// Snapshot recovery can subsume a board event, so it advances the first value.
func (c *Client) ProjectTaskBoardRevision(project protocol.ProjectID) (inventory, board uint64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.project.taskInventory, c.project.taskBoards[project]
}

func (c *Client) ListProjectTaskWork(ctx context.Context, project protocol.ProjectID, before *string) (protocol.ProjectTaskBoardView, error) {
	limit := uint16(50)
	out, err := c.read(ctx, protocol.Command{Kind: "list_project_task_work", Data: protocol.ReadProjectTaskInput{Project: &project, Before: before, Limit: &limit}})
	if err != nil {
		return protocol.ProjectTaskBoardView{}, err
	}
	if out.Kind != "project_task_board" {
		return protocol.ProjectTaskBoardView{}, fault(protocol.ErrorCodeInternal, "project task board response expected")
	}
	return payload[protocol.ProjectTaskBoardView](out.Data)
}

func (c *Client) PrepareProjectTodo(input protocol.CreateProjectTodoInput) protocol.Request {
	return c.Prepare(protocol.Command{Kind: "create_project_todo", Data: input})
}

func (c *Client) PrepareStartProjectTask(input protocol.StartProjectTaskInput) protocol.Request {
	return c.Prepare(protocol.Command{Kind: "start_project_task", Data: input})
}

// ChangeProjectTask either executes a new request or only checks the original
// request's outcome. Checking never executes an uncertain mutation again.
func (c *Client) ChangeProjectTask(ctx context.Context, request protocol.Request, check bool) (protocol.ProjectTaskWork, error) {
	var out protocol.Output
	var err error
	if check {
		resolution, resolveErr := c.Resolve(ctx, request)
		if resolveErr != nil {
			return protocol.ProjectTaskWork{}, unknownCompletion()
		}
		out, err = resolution.Result()
	} else {
		out, err = c.Settle(ctx, request)
	}
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if out.Kind != "project_task_work" {
		return protocol.ProjectTaskWork{}, fault(protocol.ErrorCodeInternal, "project task work response expected")
	}
	return payload[protocol.ProjectTaskWork](out.Data)
}
