package live

import (
	"context"
	"strconv"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func (r *Runtime) projectTaskActions(project *viewmodel.Project, selectedPath string) *shell.ProjectTaskActions {
	if r.parent != nil || project == nil || project.Host != r.controller.Target().String() {
		return nil
	}
	id, err := protocol.ParseProjectID(project.ID)
	if err != nil {
		return nil
	}
	return &shell.ProjectTaskActions{
		Worktree: selectedPath,
		Revision: func() (uint64, uint64) {
			return r.controller.ProjectTaskBoardRevision(id)
		},
		Read: func(before *string, done func(protocol.ProjectTaskBoardView, bool)) context.CancelFunc {
			ctx, cancel := context.WithCancel(r.ctx)
			r.async(func() {
				board, err := r.controller.ListProjectTaskWork(ctx, id, before)
				r.enqueue(func(c *ui.Context) {
					if ctx.Err() != nil {
						return
					}
					cancel()
					if err != nil {
						kit.Toast(c, kit.Failed, i18n.T(c, "project_tasks_load_failed"))
					}
					done(board, err == nil)
				})
			})
			return cancel
		},
		Checking: func(item uint64) bool {
			_, unknown := r.uncertain[projectTaskRequestKey(id, item)]
			return unknown
		},
		Create: func(input protocol.CreateProjectTodoInput, done func(bool)) {
			input.Project = id
			r.changeProjectTask(projectTaskRequestKey(id, 0), "project_tasks_created", done,
				func() (protocol.Request, error) { return r.controller.PrepareProjectTodo(input), nil })
		},
		Start: func(input protocol.StartProjectTaskInput, path string, done func(bool)) {
			input.Project = id
			key := projectTaskRequestKey(id, *input.Item)
			r.changeProjectTask(key, "project_tasks_started", done, func() (protocol.Request, error) {
				if path != "" {
					worktree, ok := r.projectWorktree(project, path)
					if !ok {
						return protocol.Request{}, &protocol.Fault{Code: protocol.ErrorCodeConflict, Message: "selected project task worktree has changed"}
					}
					input.Worktree = &worktree.ID
				}
				return r.controller.PrepareStartProjectTask(input), nil
			})
		},
		Open: func(session protocol.SessionID) {
			r.project()
			conversation := r.App.Data.Find(session.String())
			if conversation == nil || conversation.Node != project.Host {
				r.enqueue(func(c *ui.Context) { kit.Toast(c, kit.Failed, i18n.T(c, "unavailable")) })
				return
			}
			r.App.OpenConversationOn(project.Host, session.String())
		},
	}
}

func projectTaskRequestKey(project protocol.ProjectID, item uint64) string {
	return "project-task/" + project.String() + "/" + strconv.FormatUint(item, 10)
}

func (r *Runtime) changeProjectTask(key, success string, done func(bool), prepare func() (protocol.Request, error)) {
	if r.busy[key] {
		done(false)
		return
	}
	request, checking := r.uncertain[key]
	if !checking {
		var err error
		request, err = prepare()
		if err != nil {
			r.enqueue(func(c *ui.Context) {
				r.report(c, err, "project_tasks_changed")
				done(false)
			})
			return
		}
	}
	r.busy[key] = true
	r.async(func() {
		_, err := r.controller.ChangeProjectTask(r.ctx, request, checking)
		r.enqueue(func(c *ui.Context) {
			delete(r.busy, key)
			switch {
			case client.Retained(err):
				r.uncertain[key] = request
				kit.Toast(c, kit.Uncertain, i18n.T(c, "project_tasks_uncertain"))
			case err != nil:
				delete(r.uncertain, key)
				if client.Released(err) && faultCode(err) == protocol.ErrorCodeOutcomeUnknown {
					kit.Toast(c, kit.Uncertain, i18n.T(c, "project_tasks_unconfirmed"))
				} else {
					r.report(c, err, "project_tasks_changed")
				}
			default:
				delete(r.uncertain, key)
				kit.Toast(c, kit.Done, i18n.T(c, success))
			}
			done(err == nil)
		})
	})
}
