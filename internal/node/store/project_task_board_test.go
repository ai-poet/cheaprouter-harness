package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestProjectTaskBoardReopen(t *testing.T) {
	t.Parallel()
	profile, node, storage := schemaFixture(t)
	ctx := t.Context()
	firstPath, secondPath := t.TempDir(), t.TempDir()
	task := protocol.NewRequestID()
	var project, other protocol.ProjectID
	var created protocol.ProjectTaskWork
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		var err error
		if project, err = projectTaskFixtureProject(ctx, db, firstPath); err != nil {
			return err
		}
		if other, err = projectTaskFixtureProject(ctx, db, secondPath); err != nil {
			return err
		}
		input := protocol.CreateProjectTodoInput{Project: project, Title: "Document the interface", Message: "Describe the inputs",
			AcceptanceCriteria: []string{"Include a worked example"}, Human: true}
		created, err = CreateProjectTodo(ctx, db, task, input, 101)
		if err != nil || created.State != protocol.ProjectTaskWorkTodo || created.Revision != 1 || created.BoardItem != 1 {
			return fmt.Errorf("create: %+v, %v", created, err)
		}
		if _, err = CreateProjectTodo(ctx, db, task, input, 102); !projectTaskFault(err, protocol.ErrorCodeConflict) {
			return fmt.Errorf("duplicate card should conflict: %v", err)
		}
		next, err := CreateProjectTodo(ctx, db, protocol.NewRequestID(), input, 103)
		if err != nil || next.BoardItem != 2 {
			return fmt.Errorf("duplicate created a numbering gap: %+v, %v", next, err)
		}
		input.Project = other
		next, err = CreateProjectTodo(ctx, db, protocol.NewRequestID(), input, 104)
		if err != nil || next.BoardItem != 1 {
			return fmt.Errorf("project numbers are not independent: %+v, %v", next, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := storage.Close(); err != nil {
		t.Fatal(err)
	}
	storage = reopenSchemaFixture(t, profile, node)
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		query := protocol.ReadProjectTaskInput{Project: &project, Limit: new(uint16(1))}
		page, next, err := ReadProjectTaskCards(ctx, db, query)
		if err != nil || len(page) != 1 || page[0].BoardItem != 2 || next == nil || *next != "2" {
			return fmt.Errorf("first page: %+v, %v", page, err)
		}
		query.Before = next
		page, next, err = ReadProjectTaskCards(ctx, db, query)
		if err != nil || len(page) != 1 || !reflect.DeepEqual(page[0], created) || next != nil {
			return fmt.Errorf("reopened card or next page changed: %+v, %v", page, err)
		}
		if exists, err := ProjectTaskExists(ctx, db, other, task); err != nil || exists {
			return fmt.Errorf("task lookup crossed projects: %v, %v", exists, err)
		}
		if exists, err := ProjectTaskExists(ctx, db, project, task); err != nil || !exists {
			return fmt.Errorf("task lookup lost card: %v, %v", exists, err)
		}
		input := protocol.AssignProjectTaskOwnerInput{Project: project, Item: created.BoardItem, Revision: created.Revision}
		updated, err := AssignProjectTaskOwner(ctx, db, input, 105)
		if err != nil {
			return err
		}
		want := created
		want.Owner, want.Revision, want.UpdatedAt = protocol.ProjectTaskOwnerSelection{}, 2, 105
		if !reflect.DeepEqual(want, updated) {
			return fmt.Errorf("assign changed fields other than owner and revision: %+v", updated)
		}
		if _, err = AssignProjectTaskOwner(ctx, db, input, 106); !projectTaskFault(err, protocol.ErrorCodeRevisionConflict) {
			return fmt.Errorf("stale assignment should conflict: %v", err)
		}
		if _, err = BindProjectTaskTurn(ctx, db, created); !projectTaskFault(err, protocol.ErrorCodeRevisionConflict) {
			return fmt.Errorf("stale bind should conflict: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectTaskBoardTurnSettlement(t *testing.T) {
	t.Parallel()
	storage, node, fixture, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	projectPath := t.TempDir()
	ctx := t.Context()
	var project protocol.ProjectID
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		var err error
		project, err = projectTaskFixtureProject(ctx, db, projectPath)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name, detail string
		claim        bool
		status       protocol.ConversationStatus
	}{
		{name: "completed", claim: true, status: protocol.ConversationStatusCompleted},
		{name: "failed and retried", claim: true, status: protocol.ConversationStatusFailed, detail: "failed"},
		{name: "running stop", claim: true, status: protocol.ConversationStatusCancelled, detail: "cancelled"},
		{name: "queued stop", detail: "cancelled"},
		{name: "queued input removal", detail: "cancelled"},
		{name: "session removal", detail: "cancelled"},
		{name: "restart recovery", claim: true, status: protocol.ConversationStatusInterrupted, detail: "interrupted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
				out, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Project: &project, Config: &fixture.Config})
				if err != nil {
					return err
				}
				session := out.Data.(protocol.Session)
				work, err := projectTaskFixtureBind(ctx, db, storage, node, project, session, now)
				if err != nil {
					return err
				}
				if test.claim {
					inv, _, err := ClaimNext(ctx, db, now.Add(time.Second))
					if err != nil || inv == nil || inv.Run.Turn != *work.Turn {
						return fmt.Errorf("claim did not take the card turn: %+v, %v", inv, err)
					}
				}
				at := now.Add(2 * time.Second)
				command := func(kind string, payload any) ([]protocol.Event, error) {
					request := protocol.NewRequest(node, protocol.Command{Kind: kind, Data: payload})
					_, events, err := ExecuteAgentCommand(ctx, db, node, storage.Profile, node, request, at)
					return events, err
				}
				var events []protocol.Event
				switch test.name {
				case "queued stop", "running stop":
					events, err = command("stop_turn", &protocol.CommandStopTurnPayload{Turn: *work.Turn})
					if test.claim && err == nil {
						// Even a nominal success from a stopping run ends cancelled.
						if err = checkProjectTaskEvents(events, project, 0); err != nil {
							return err
						}
						_, events, err = FinishTurn(ctx, db, *work.Turn, protocol.ConversationStatusCompleted, nil, at)
					}
				case "queued input removal":
					events, err = command("remove_queued_turn", &protocol.CommandRemoveQueuedTurnPayload{Turn: *work.Turn, ExpectedRevision: 1})
				case "session removal":
					_, events, err = removeSessionTrees(ctx, db, []protocol.SessionID{session.ID}, at)
				case "restart recovery":
					queued, err := projectTaskFixtureBind(ctx, db, storage, node, project, session, at)
					if err != nil {
						return err
					}
					recovered, err := RecoverRuns(ctx, db, at)
					if err != nil {
						return err
					}
					if got, err := ReadProjectTaskCard(ctx, db, project, queued.BoardItem); err != nil || !reflect.DeepEqual(queued, got) {
						return fmt.Errorf("recovery changed a durable queued card: %+v, %v", got, err)
					}
					events = recovered
				default:
					failure := (*protocol.Fault)(nil)
					if test.status == protocol.ConversationStatusFailed {
						failure = &protocol.Fault{Code: protocol.ErrorCodeOutcomeUnknown, Message: "private conversation details"}
					}
					_, events, err = FinishTurn(ctx, db, *work.Turn, test.status, failure, at)
				}
				if err != nil {
					return err
				}
				if err := checkProjectTaskEvents(events, project, 1); err != nil {
					return err
				}
				want := work
				want.State, want.Detail, want.UpdatedAt, want.Revision = protocol.ProjectTaskWorkFailed, test.detail, at.UnixMilli(), work.Revision+1
				if test.status == protocol.ConversationStatusCompleted {
					want.State = protocol.ProjectTaskWorkSubmitted
				}
				if got, err := ReadProjectTaskCard(ctx, db, project, work.BoardItem); err != nil || !reflect.DeepEqual(want, got) {
					return fmt.Errorf("settlement did not preserve the linked card: got %+v, want %+v, err %v", got, want, err)
				}
				run, err := ReadAgentRun(ctx, db, *work.Turn)
				if err != nil {
					return err
				}
				repeated, err := appendProjectTaskTurnEvent(ctx, db, nil, run)
				if err != nil || len(repeated) != 0 {
					return fmt.Errorf("repeated settlement emitted changes: %+v, %v", repeated, err)
				}
				if test.status == protocol.ConversationStatusFailed {
					at = at.Add(time.Second)
					retried, err := command("start_queued_turn", &protocol.CommandStartQueuedTurnPayload{Turn: *work.Turn})
					if err != nil {
						return err
					}
					if err = checkProjectTaskEvents(retried, project, 1); err != nil {
						return err
					}
					want.State, want.Detail, want.UpdatedAt, want.Revision = protocol.ProjectTaskWorkInProgress, "", at.UnixMilli(), want.Revision+1
					if got, err := ReadProjectTaskCard(ctx, db, project, work.BoardItem); err != nil || !reflect.DeepEqual(want, got) {
						return fmt.Errorf("retry did not reopen the same card: %+v, %v", got, err)
					}
					_, err = command("stop_turn", &protocol.CommandStopTurnPayload{Turn: *work.Turn})
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func projectTaskFixtureProject(ctx context.Context, db *sql.Conn, path string) (protocol.ProjectID, error) {
	owner, err := LocalUser(ctx, db)
	if err != nil {
		return protocol.ProjectID{}, err
	}
	input := protocol.DefaultProjectsDraft()
	input.Name, input.Path = "Board", path
	out, _, err := createProject(ctx, db, owner.ID, input, PreparedPaths{Path: path})
	if err != nil {
		return protocol.ProjectID{}, err
	}
	return out.Data.(protocol.Project).ID, nil
}

func projectTaskFixtureBind(ctx context.Context, db *sql.Conn, storage *Store, node protocol.NodeID, project protocol.ProjectID, session protocol.Session, now time.Time) (protocol.ProjectTaskWork, error) {
	card, err := CreateProjectTodo(ctx, db, protocol.NewRequestID(), protocol.CreateProjectTodoInput{Project: project, Title: "Fixture", Message: "Fixture input", Human: true}, now.UnixMilli())
	if err != nil {
		return card, err
	}
	out, err := queueFixtureCommand(ctx, db, storage, node, "submit_turn", &protocol.CommandSubmitTurnPayload{
		Session: session.ID, ExpectedRevision: session.Revision, Message: protocol.ConversationInput{Text: card.Message},
	}, now)
	if err != nil {
		return card, err
	}
	turn := out.Data.(protocol.QueuedTurn)
	card.Session, card.Turn, card.Worktree = &session.ID, &turn.ID, session.Worktree
	card.Mode, card.Permission = turn.Config.Mode, turn.Config.Permission
	return BindProjectTaskTurn(ctx, db, card)
}

func projectTaskFault(err error, code protocol.ErrorCode) bool {
	var fault *protocol.Fault
	return errors.As(err, &fault) && fault.Code == code
}

func checkProjectTaskEvents(events []protocol.Event, project protocol.ProjectID, want int) error {
	var count int
	for _, event := range events {
		if event.Kind != projectTaskChangedKind {
			continue
		}
		payload, ok := event.Data.(protocol.EventProjectTaskWorkChangedPayload)
		if !ok || payload.Project != project {
			return fmt.Errorf("unexpected board event: %+v", event)
		}
		count++
	}
	if count != want {
		return fmt.Errorf("got %d board events, want %d", count, want)
	}
	return nil
}
