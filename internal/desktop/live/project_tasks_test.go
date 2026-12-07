package live

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestProjectTaskBoardViewRetainsFailedCreateDraftAndDispatches(t *testing.T) {
	app := shell.New(preview.Load())
	project := app.Data.Projects[0]
	reads, creates, starts := 0, 0, 0
	var deliver func(protocol.ProjectTaskBoardView, bool)
	role := protocol.NewRoleID()
	board := protocol.ProjectTaskBoardView{
		Roles: []protocol.ProjectTaskOwnerChoice{{ID: role.String(), Name: "Fixture Bot", Revision: 2}},
	}
	app.OpenProject(project, shell.ProjectActions{Tasks: &shell.ProjectTaskActions{
		Revision: func() (uint64, uint64) { return 1, 0 },
		Read: func(_ *string, done func(protocol.ProjectTaskBoardView, bool)) context.CancelFunc {
			reads++
			deliver = done
			return func() { deliver = nil }
		},
		Checking: func(uint64) bool { return false },
		Create: func(input protocol.CreateProjectTodoInput, done func(bool)) {
			creates++
			if input.Title != "Keep this title" {
				t.Errorf("submitted title = %q", input.Title)
			}
			if creates == 2 {
				board.Items = []protocol.ProjectTaskWork{{BoardItem: 1, Revision: 1, Title: input.Title, State: protocol.ProjectTaskWorkTodo}}
			}
			done(creates == 2)
		},
		Start: func(input protocol.StartProjectTaskInput, path string, done func(bool)) {
			starts++
			if input.Item == nil || *input.Item != 1 || input.Revision == nil || *input.Revision != 1 ||
				input.Role == nil || input.Role.ID != role || input.Role.Revision != 2 || input.Team != nil ||
				input.Mode != string(protocol.WorkModeCode) || input.Permission == nil || *input.Permission != protocol.PermissionAsk || path != "" {
				t.Errorf("wrong dispatch defaults: %+v (worktree %q)", input, path)
			}
			board.Items[0].State = protocol.ProjectTaskWorkInProgress
			done(true)
		},
	}})
	tester := ui.NewTesterWith(app.View, 1280, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	tester.SetLocale("en")
	tr := func(key string) string { return i18n.In("en", key) }
	frame := func() {
		tester.Advance(300 * time.Millisecond)
		tester.Frame()
		if done := deliver; done != nil {
			deliver = nil
			done(board, true)
			tester.Frame()
		}
	}
	clickText := func(label string) {
		t.Helper()
		if err := tester.Click(label); err != nil {
			t.Fatalf("%v; visible: %v", err, tester.Texts())
		}
		frame()
	}
	click := func(key string) { t.Helper(); clickText(tr(key)) }
	frame()
	if reads != 0 {
		t.Fatal("board loaded before it was visible")
	}
	click("project_tasks")
	if reads != 1 || !tester.HasText(tr("project_tasks_empty")) {
		t.Fatalf("task tab did not load the empty board: %v", tester.Texts())
	}
	click("project_tasks_new")
	click("project_tasks_title")
	tester.Type("Keep this title")
	frame()
	click("settings_save")
	click("settings_save")
	if creates != 2 || !tester.HasText("Keep this title") || !tester.HasText(tr("project_tasks_todo")) {
		t.Fatalf("failed save did not preserve draft or successful save did not render the card: %v", tester.Texts())
	}
	click("project_tasks_dispatch")
	click("project_tasks_select_recipient")
	clickText("Fixture Bot · " + tr("project_tasks_bot"))
	// The dialog title and the card behind it share the button's label.
	// Click the primary action immediately to the right of Cancel.
	cancel, found := tester.Find(tr("settings_cancel"))
	if !found {
		t.Fatal("dispatch footer not visible")
	}
	tester.ClickAt(cancel.X+cancel.W+30, cancel.Y+cancel.H/2)
	frame()
	if starts != 1 || !tester.HasText(tr("project_tasks_in_progress")) {
		t.Fatalf("dispatch calls = %d; visible: %v", starts, tester.Texts())
	}
}

type projectTaskFixtureTransport struct {
	conversationTestTransport
	stream *conversationTestSubscription
}

func (source *projectTaskFixtureTransport) Subscribe(ctx context.Context, topic protocol.Topic) (link.Subscription, error) {
	if topic.Kind == "node" {
		source.stream.updates <- protocol.Update{Kind: "snapshot", Data: source.snapshot}
		return source.stream, nil
	}
	return source.conversationTestTransport.Subscribe(ctx, topic)
}

func TestProjectTaskActionsScopeBoardReadsAndInspectTheOriginalDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		snapshot := protocol.DefaultSnapshot()
		snapshot.Node = protocol.NodeID{1}
		projectID, otherID, worktreeID := protocol.ProjectID{1}, protocol.ProjectID{2}, protocol.WorktreeID{3}
		snapshot.Worktrees = []protocol.Worktree{{ID: worktreeID, Project: &projectID, Path: "/fixture/wt"}}
		source := &projectTaskFixtureTransport{
			conversationTestTransport: conversationTestTransport{snapshot: snapshot},
			stream:                    &conversationTestSubscription{updates: make(chan protocol.Update, 1), closed: make(chan struct{})},
		}
		card := protocol.ProjectTaskWork{Project: projectID, BoardItem: 3, Revision: 4, State: protocol.ProjectTaskWorkTodo, Title: "Fixture"}
		work := card
		work.State = protocol.ProjectTaskWorkInProgress
		dispatched := protocol.Output{Kind: "project_task_work", Data: work}
		inspections := 0
		source.handle = func(request protocol.Request) (link.Response, bool) {
			switch request.Command.Kind {
			case "list_project_task_work":
				return link.Response{Output: protocol.Output{Kind: "project_task_board", Data: protocol.ProjectTaskBoardView{Items: []protocol.ProjectTaskWork{card}}}}, true
			case "create_project_todo":
				return link.Response{Fault: &protocol.Fault{Code: protocol.ErrorCodeConflict, Message: "fixture conflict"}}, true
			case "start_project_task":
				return link.Response{Fault: &protocol.Fault{Code: protocol.ErrorCodeOutcomeUnknown}}, true
			case "inspect_request":
				inspections++
				input, _ := detail[protocol.CommandInspectRequestPayload](request.Command.Data)
				outcome := protocol.RequestOutcome{Kind: "admitted"}
				if inspections == 2 {
					outcome = protocol.RequestOutcome{Kind: "completed", Data: protocol.Result[protocol.Output, protocol.Fault]{Ok: &dispatched}}
				}
				return link.Response{Output: protocol.Output{Kind: "request_outcome", Data: protocol.OutputRequestOutcomePayload{ID: input.ID, Outcome: outcome}}}, true
			default:
				return link.Response{}, false
			}
		}
		controller := client.New(source)
		t.Cleanup(func() { _ = controller.Close() })
		if err := controller.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		r := &Runtime{controller: controller, ctx: t.Context(), busy: map[string]bool{}, uncertain: map[string]protocol.Request{}}
		tester := ui.NewTesterWith(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			r.mu.Lock()
			queue := r.queue
			r.queue = nil
			r.mu.Unlock()
			for _, apply := range queue {
				apply(c)
			}
		}, 1, 1, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
		flush := func() {
			synctest.Wait()
			tester.Frame()
		}
		project := &viewmodel.Project{ID: projectID.String(), Host: snapshot.Node.String()}
		actions := r.projectTaskActions(project, "/fixture/wt")
		if actions == nil || actions.Worktree != "/fixture/wt" || r.projectTaskActions(&viewmodel.Project{Host: (protocol.NodeID{9}).String(), ID: project.ID}, "") != nil {
			t.Fatal("task actions did not stay on the local project route")
		}
		other := r.projectTaskActions(&viewmodel.Project{Host: project.Host, ID: otherID.String()}, "")
		inventory, revision := actions.Revision()
		source.stream.updates <- protocol.Update{Kind: "event", Data: protocol.EventEnvelope{
			Node: snapshot.Node, Cursor: snapshot.Cursor + 1,
			Event: protocol.Event{Kind: "project_task_work_changed", Data: protocol.EventProjectTaskWorkChangedPayload{Project: projectID}},
		}}
		synctest.Wait()
		if epoch, got := actions.Revision(); epoch != inventory || got <= revision {
			t.Fatalf("board invalidation = (%d, %d), was (%d, %d)", epoch, got, inventory, revision)
		}
		if _, got := other.Revision(); got != 0 {
			t.Fatalf("the other project was invalidated: %d", got)
		}
		seen := false
		cancel := actions.Read(nil, func(board protocol.ProjectTaskBoardView, ok bool) {
			seen = ok && len(board.Items) == 1 && board.Items[0].BoardItem == card.BoardItem
		})
		defer cancel()
		flush()
		if !seen {
			t.Fatal("typed project task read did not deliver the card")
		}
		results := []bool{}
		done := func(ok bool) { results = append(results, ok) }
		actions.Create(protocol.CreateProjectTodoInput{Title: "Draft", AcceptanceCriteria: []string{"Verify"}}, done)
		flush()
		if len(results) != 1 || results[0] || actions.Checking(0) {
			t.Fatalf("known create failure did not settle: %v", results)
		}

		permission := protocol.PermissionAsk
		teamRevision := uint64(7)
		actions.Start(protocol.StartProjectTaskInput{
			Item: &card.BoardItem, Revision: &card.Revision, Mode: string(protocol.WorkModeFlagship), Permission: &permission,
			Team: &protocol.TeamSelection{ID: protocol.TeamID{4}, Revision: &teamRevision},
		}, actions.Worktree, done)
		flush()
		if len(results) != 2 || results[1] || !actions.Checking(card.BoardItem) {
			t.Fatalf("uncertain dispatch did not retain its request: %v", results)
		}
		actions.Start(protocol.StartProjectTaskInput{Item: &card.BoardItem}, "", done)
		flush()
		if len(results) != 3 || !results[2] || actions.Checking(card.BoardItem) {
			t.Fatalf("dispatch check did not settle the original request: %v", results)
		}
		source.mu.Lock()
		defer source.mu.Unlock()
		if len(source.requests) != 5 {
			t.Fatalf("got %d requests; wanted one read, create, dispatch, and two inspections", len(source.requests))
		}
		read, _ := detail[protocol.ReadProjectTaskInput](source.requests[0].Command.Data)
		create, _ := detail[protocol.CreateProjectTodoInput](source.requests[1].Command.Data)
		start, _ := detail[protocol.StartProjectTaskInput](source.requests[2].Command.Data)
		if read.Project == nil || *read.Project != projectID || create.Project != projectID ||
			create.Title != "Draft" || len(create.AcceptanceCriteria) != 1 || start.Project != projectID ||
			start.Worktree == nil || *start.Worktree != worktreeID || start.Mode != string(protocol.WorkModeFlagship) ||
			start.Permission == nil || *start.Permission != permission || start.Role != nil || start.Team == nil ||
			start.Team.Revision == nil || *start.Team.Revision != teamRevision ||
			start.Revision == nil || *start.Revision != card.Revision {
			t.Fatalf("unexpected scoped commands: read=%#v create=%#v start=%#v", read, create, start)
		}
		for _, check := range source.requests[3:] {
			query, _ := detail[protocol.CommandInspectRequestPayload](check.Command.Data)
			if check.Command.Kind != "inspect_request" || query.ID != source.requests[2].ID {
				t.Fatalf("dispatch check did not inspect the admitted request: %#v", check)
			}
		}
	})
}
