package store

import (
	"context"
	"database/sql"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const projectTaskChangedKind = "project_task_work_changed"

// ProjectTaskChanged invalidates the project board without putting card data
// in the event stream.
func ProjectTaskChanged(project protocol.ProjectID) protocol.Event {
	return protocol.Event{
		Kind: projectTaskChangedKind,
		Data: protocol.EventProjectTaskWorkChangedPayload{Project: project},
	}
}

// CreateProjectTodo allocates a stable project-local number in the caller's
// writer transaction. The board has no physical card deletion path.
func CreateProjectTodo(ctx context.Context, db *sql.Conn, task protocol.RequestID, input protocol.CreateProjectTodoInput, now int64) (protocol.ProjectTaskWork, error) {
	input.Title, input.Message = strings.TrimSpace(input.Title), strings.TrimSpace(input.Message)
	if input.Title == "" || len(input.Title) > 512 || len(input.AcceptanceCriteria) > 32 {
		return protocol.ProjectTaskWork{}, invalid("project task requires a title of at most 512 bytes and up to 32 acceptance criteria")
	}
	size := len(input.Title) + len(input.Message)
	for _, criterion := range input.AcceptanceCriteria {
		if strings.TrimSpace(criterion) == "" {
			return protocol.ProjectTaskWork{}, invalid("project task acceptance criteria must be nonempty")
		}
		size += len(criterion)
	}
	if size > 16*1024 {
		return protocol.ProjectTaskWork{}, invalid("project task text exceeds 16 KiB")
	}
	var last uint64
	if err := db.QueryRowContext(ctx, `SELECT coalesce(max(item),0) FROM project_task_cards WHERE project=?1`, input.Project.String()).Scan(&last); err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if last >= math.MaxInt64 {
		return protocol.ProjectTaskWork{}, fault(protocol.ErrorCodeConflict, "project task numbers are exhausted")
	}
	work := protocol.ProjectTaskWork{
		ID: task, Project: input.Project, BoardItem: last + 1, Revision: 1,
		Title: input.Title, Message: input.Message, AcceptanceCriteria: input.AcceptanceCriteria, Owner: input.OwnerSelection(),
		State: protocol.ProjectTaskWorkTodo, CreatedAt: now, UpdatedAt: now,
	}
	body, err := encode(work)
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	result, err := db.ExecContext(ctx, `INSERT INTO project_task_cards(project,item,task,revision,state,body)
		VALUES(?1,?2,?3,1,'todo',?4) ON CONFLICT(project,task) DO NOTHING`,
		work.Project.String(), work.BoardItem, work.ID.String(), body)
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if count, err := result.RowsAffected(); err != nil {
		return protocol.ProjectTaskWork{}, err
	} else if count == 0 {
		return protocol.ProjectTaskWork{}, fault(protocol.ErrorCodeConflict, "project task already exists")
	}
	return work, nil
}

func AssignProjectTaskOwner(ctx context.Context, db *sql.Conn, input protocol.AssignProjectTaskOwnerInput, now int64) (protocol.ProjectTaskWork, error) {
	work, err := ReadProjectTaskCard(ctx, db, input.Project, input.Item)
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if err = checkRevision(work.Revision, input.Revision); err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	work.Owner, work.UpdatedAt = input.OwnerSelection(), now
	return updateProjectTaskCard(ctx, db, work, work.State)
}

func ReadProjectTaskCard(ctx context.Context, db *sql.Conn, project protocol.ProjectID, item uint64) (protocol.ProjectTaskWork, error) {
	if item == 0 || item > math.MaxInt64 {
		return protocol.ProjectTaskWork{}, invalid("invalid project task number")
	}
	work, err := readBody[protocol.ProjectTaskWork](ctx, db, `SELECT body FROM project_task_cards WHERE project=?1 AND item=?2`, project.String(), item)
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if work == nil {
		return protocol.ProjectTaskWork{}, fault(protocol.ErrorCodeNotFound, "project task not found")
	}
	return *work, nil
}

// ReadProjectTaskCards lists newest board numbers first. Before is the
// exclusive board number from the end of the preceding page, in decimal.
func ReadProjectTaskCards(ctx context.Context, db *sql.Conn, input protocol.ReadProjectTaskInput) ([]protocol.ProjectTaskWork, *string, error) {
	if input.Project == nil || *input.Project == (protocol.ProjectID{}) {
		return nil, nil, invalid("a project is required to read its board")
	}
	limit := uint16(50)
	if input.Limit != nil && *input.Limit != 0 {
		limit = min(*input.Limit, 100)
	}
	query := `SELECT c.body FROM project_task_cards c WHERE c.project=?`
	args := []any{input.Project.String()}
	if input.Before != nil {
		before, err := strconv.ParseUint(*input.Before, 10, 63)
		if err != nil || before == 0 || strconv.FormatUint(before, 10) != *input.Before {
			return nil, nil, invalid("invalid project task cursor")
		}
		query += ` AND c.item<?`
		args = append(args, before)
	}
	if input.Item != nil {
		if *input.Item == 0 || *input.Item > math.MaxInt64 {
			return nil, nil, invalid("invalid project task number")
		}
		query += ` AND c.item=?`
		args = append(args, *input.Item)
	}
	if input.Task != nil {
		query += ` AND c.task=?`
		args = append(args, input.Task.String())
	}
	if input.Session != nil {
		query += ` AND c.turn IN (SELECT id FROM turns WHERE session=?)`
		args = append(args, input.Session.String())
	}
	items, err := readBodies[protocol.ProjectTaskWork](ctx, db, query+` ORDER BY c.item DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil || len(items) <= int(limit) {
		return items, nil, err
	}
	items = items[:limit]
	next := strconv.FormatUint(items[len(items)-1].BoardItem, 10)
	return items, &next, nil
}

func ProjectTaskExists(ctx context.Context, db *sql.Conn, project protocol.ProjectID, task protocol.RequestID) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_task_cards WHERE project=?1 AND task=?2)`, project.String(), task.String()).Scan(&exists)
	return exists, err
}

// BindProjectTaskTurn attaches the exact newly admitted turn to a Todo. Use
// the current row's card data: starting work only sets execution fields.
func BindProjectTaskTurn(ctx context.Context, db *sql.Conn, work protocol.ProjectTaskWork) (protocol.ProjectTaskWork, error) {
	card, err := ReadProjectTaskCard(ctx, db, work.Project, work.BoardItem)
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if err = checkRevision(card.Revision, work.Revision); err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if card.ID != work.ID || card.State != protocol.ProjectTaskWorkTodo {
		return protocol.ProjectTaskWork{}, fault(protocol.ErrorCodeConflict, "project task is not a matching Todo")
	}
	if work.Session == nil || work.Turn == nil {
		return protocol.ProjectTaskWork{}, invalid("project task requires an admitted session and turn")
	}
	var available bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM turns t JOIN sessions s ON s.id=t.session JOIN agent_runs a ON a.turn=t.id
		WHERE t.id=?1 AND t.session=?2 AND s.project=?3 AND t.kind='task'
		AND json_extract(a.body,'$.status')='queued'
		AND NOT EXISTS(SELECT 1 FROM project_task_cards c WHERE c.turn=t.id))`,
		work.Turn.String(), work.Session.String(), work.Project.String()).Scan(&available)
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if !available {
		return protocol.ProjectTaskWork{}, fault(protocol.ErrorCodeConflict, "turn is unavailable for this project task")
	}
	capture, err := readTurnCapture(ctx, db, *work.Turn)
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if !allowsTaskTurnPermission(work.Permission, capture.Config.Permission) {
		return protocol.ProjectTaskWork{}, fault(protocol.ErrorCodePermissionDenied, "bound turn permission exceeds project task policy")
	}
	card.Worktree, card.Session, card.Turn = work.Worktree, work.Session, work.Turn
	card.Team, card.Role, card.Source, card.SourceTurn = work.Team, work.Role, work.Source, work.SourceTurn
	card.Mode, card.Permission = work.Mode, work.Permission
	card.State, card.Detail, card.UpdatedAt = protocol.ProjectTaskWorkInProgress, "", work.UpdatedAt
	return updateProjectTaskCard(ctx, db, card, protocol.ProjectTaskWorkTodo)
}

func updateProjectTaskCard(ctx context.Context, db *sql.Conn, work protocol.ProjectTaskWork, expectedState protocol.ProjectTaskWorkState) (protocol.ProjectTaskWork, error) {
	expectedRevision := work.Revision
	var err error
	if work.Revision, err = nextRevision(expectedRevision); err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	body, err := encode(work)
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	var turn any
	if work.Turn != nil {
		turn = work.Turn.String()
	}
	result, err := db.ExecContext(ctx, `UPDATE project_task_cards SET turn=?1,revision=?2,state=?3,body=?4
		WHERE project=?5 AND item=?6 AND revision=?7 AND state=?8`, turn, work.Revision, string(work.State), body,
		work.Project.String(), work.BoardItem, expectedRevision, string(expectedState))
	if err != nil {
		return protocol.ProjectTaskWork{}, err
	}
	if count, err := result.RowsAffected(); err != nil {
		return protocol.ProjectTaskWork{}, err
	} else if count != 1 {
		return protocol.ProjectTaskWork{}, fault(protocol.ErrorCodeRevisionConflict, "project task changed; reload before editing")
	}
	return work, nil
}

// appendProjectTaskTurnEvent settles a bound card from the final stored run
// facts. Unfinished stops (including stopped children pending settlement) are
// not terminal. Project readers see fixed outcome details rather than a
// potentially private conversation fault message.
func appendProjectTaskTurnEvent(ctx context.Context, db *sql.Conn, events []protocol.Event, run protocol.ConversationRun) ([]protocol.Event, error) {
	if run.FinishedMs == nil {
		return events, nil
	}
	var state protocol.ProjectTaskWorkState
	var detail string
	switch run.Status {
	case protocol.ConversationStatusCompleted:
		state = protocol.ProjectTaskWorkSubmitted
	case protocol.ConversationStatusFailed, protocol.ConversationStatusCancelled, protocol.ConversationStatusInterrupted:
		state, detail = protocol.ProjectTaskWorkFailed, string(run.Status)
	default:
		return events, nil
	}
	return transitionProjectTaskTurn(ctx, db, events, run.Turn, protocol.ProjectTaskWorkInProgress, state, detail, *run.FinishedMs)
}

// retryProjectTaskTurn follows an explicit queue retry of retained input. The
// same canonical turn remains bound, so a later outcome can settle it again.
func retryProjectTaskTurn(ctx context.Context, db *sql.Conn, events []protocol.Event, run protocol.ConversationRun, now time.Time) ([]protocol.Event, error) {
	return transitionProjectTaskTurn(ctx, db, events, run.Turn, protocol.ProjectTaskWorkFailed, protocol.ProjectTaskWorkInProgress, "", now.UnixMilli())
}

func transitionProjectTaskTurn(ctx context.Context, db *sql.Conn, events []protocol.Event, turn protocol.TurnID, from, to protocol.ProjectTaskWorkState, detail string, now int64) ([]protocol.Event, error) {
	work, err := readBody[protocol.ProjectTaskWork](ctx, db, `SELECT body FROM project_task_cards WHERE turn=?1 AND state=?2`, turn.String(), string(from))
	if err != nil || work == nil {
		return events, err
	}
	work.State, work.Detail, work.UpdatedAt = to, detail, now
	if _, err = updateProjectTaskCard(ctx, db, *work, from); err != nil {
		return nil, err
	}
	return append(events, ProjectTaskChanged(work.Project)), nil
}

// isProjectTaskSession reports whether sessionID has any turn bound to a card
// in the single project_task_cards table.
func isProjectTaskSession(ctx context.Context, db *sql.Conn, sessionID protocol.SessionID) (bool, error) {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM project_task_cards c
		JOIN turns t ON t.id=c.turn
		WHERE t.session=?1
	)`, sessionID.String()).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

func readProjectTaskCardByTurn(ctx context.Context, db *sql.Conn, turn protocol.TurnID) (*protocol.ProjectTaskWork, error) {
	return readBody[protocol.ProjectTaskWork](ctx, db, `SELECT body FROM project_task_cards WHERE turn=?1`, turn.String())
}
