package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func CheckProjectTaskProject(ctx context.Context, db *sql.Conn, project protocol.ProjectID) error {
	if project == (protocol.ProjectID{}) {
		return invalid("project tasks require a project")
	}
	if err := CheckProjectAccess(ctx, db, project, false); err != nil {
		return err
	}
	var present bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE id=?1
		AND NOT EXISTS(SELECT 1 FROM removed_projects WHERE project=?1))`, project.String()).Scan(&present); err != nil {
		return err
	}
	if !present {
		return fault(protocol.ErrorCodeNotFound, "project does not exist")
	}
	return nil
}

func ValidateProjectTaskOwner(ctx context.Context, db *sql.Conn, owner protocol.ProjectTaskOwnerSelection) error {
	if owner.Role != nil && (owner.Team != nil || owner.Human) || owner.Team != nil && owner.Human {
		return invalid("select one task owner")
	}
	if owner.Role != nil {
		if owner.Role.ID == (protocol.RoleID{}) || owner.Role.Revision == 0 {
			return invalid("a Bot selection requires its ID and revision")
		}
		_, err := readSelectedRole(ctx, db, *owner.Role)
		return err
	}
	if owner.Team != nil {
		if owner.Team.ID == (protocol.TeamID{}) || owner.Team.Revision == nil || *owner.Team.Revision == 0 {
			return invalid("a Team selection requires its ID and revision")
		}
		_, err := ReadSelectedTeam(ctx, db, *owner.Team)
		return err
	}
	return nil
}

func projectTaskDispatchDraft(ctx context.Context, db *sql.Conn, input protocol.StartProjectTaskInput) (protocol.ConversationStart, error) {
	draft := protocol.DefaultConversationStart()
	if (input.Role == nil) == (input.Team == nil) {
		return draft, invalid("dispatch requires exactly one Bot or Team")
	}
	if err := ValidateProjectTaskOwner(ctx, db, protocol.ProjectTaskOwnerSelection{Role: input.Role, Team: input.Team}); err != nil {
		return draft, err
	}
	draft.Project, draft.Role, draft.Team = &input.Project, input.Role, input.Team
	query := `SELECT id FROM worktrees WHERE project=?1
		AND NOT EXISTS(SELECT 1 FROM removed_worktrees WHERE worktree=worktrees.id)`
	args := []any{input.Project.String()}
	if input.Worktree == nil {
		query += " AND main=1"
	} else {
		query += " AND id=?2"
		args = append(args, input.Worktree.String())
	}
	var id string
	if err := db.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return draft, fault(protocol.ErrorCodeNotFound, "worktree does not belong to the selected project")
		}
		return draft, err
	}
	worktree, err := protocol.ParseWorktreeID(id)
	if err != nil {
		return draft, err
	}
	draft.Worktree = &worktree
	if input.Role != nil {
		draft.Association = protocol.NewBotDiscussion(input.Role.ID)
	} else {
		draft.Association = protocol.NewTeamDiscussion(input.Team.ID)
	}
	return draft, nil
}

func startProjectWorkConfig(ctx context.Context, db *sql.Conn, draft protocol.ConversationStart, input protocol.StartProjectTaskInput) (protocol.SessionConfig, error) {
	mode := protocol.WorkMode(strings.TrimSpace(input.Mode))
	switch mode {
	case "", protocol.WorkModePlan:
		// Bot and Team tasks use Code instead of entering plan review.
		mode = protocol.WorkModeCode
	case protocol.WorkModeCode, protocol.WorkModeFlagship:
	default:
		return protocol.SessionConfig{}, invalid("unsupported project task mode")
	}
	permission := protocol.PermissionAsk
	if input.Permission != nil {
		switch *input.Permission {
		case protocol.PermissionAsk, protocol.PermissionProject, protocol.PermissionFull:
			permission = *input.Permission
		case protocol.PermissionSmart:
			if !SmartApprovalEnabled(ctx) {
				return protocol.SessionConfig{}, fault(protocol.ErrorCodePermissionDenied, "smart approval is disabled")
			}
			permission = *input.Permission
		default:
			return protocol.SessionConfig{}, invalid("unsupported project task permission")
		}
	}
	config, err := startSessionConfig(ctx, db, draft)
	if err != nil {
		return config, err
	}
	// Inherit the normal directory model selection, not its session's
	// execution permissions, work mode, or plugin-specific bindings.
	config.Assistant, config.Resource, config.Options = nil, nil, nil
	config.Mode, config.Permission = mode, permission
	config.Silent = false
	return config, nil
}

func StartProjectTask(ctx context.Context, db *sql.Conn, node protocol.NodeID, profile string, caller protocol.NodeID, request protocol.Request, now time.Time) (protocol.ProjectTaskWork, []protocol.Event, error) {
	input := *request.Command.Data.(*protocol.StartProjectTaskInput)
	if input.Item == nil || input.Revision == nil || *input.Item == 0 || *input.Revision == 0 || input.Title != "" || input.Message != "" {
		return protocol.ProjectTaskWork{}, nil, invalid("dispatch requires an existing card and its revision")
	}
	work, err := ReadProjectTaskCard(ctx, db, input.Project, *input.Item)
	if err != nil {
		return work, nil, err
	}
	if err := checkRevision(work.Revision, *input.Revision); err != nil {
		return work, nil, err
	}
	if work.State != protocol.ProjectTaskWorkTodo || input.Task != nil && *input.Task != work.ID {
		return work, nil, fault(protocol.ErrorCodeConflict, "task is not available for dispatch")
	}
	draft, err := projectTaskDispatchDraft(ctx, db, input)
	if err != nil {
		return work, nil, err
	}
	id, err := prepareScopedContactStart(ctx, db, &draft, true)
	if err != nil {
		return work, nil, err
	}
	config, err := startProjectWorkConfig(ctx, db, draft, input)
	if err != nil {
		return work, nil, err
	}
	var events []protocol.Event
	var session protocol.Session
	var roles protocol.RoleSnapshot
	if id == (protocol.SessionID{}) {
		// An explicit task grant is not a grant to later ordinary messages.
		baseline := config
		baseline.Permission = protocol.PermissionAsk
		session, events, err = createContactSession(ctx, db, node, profile, draft, baseline, nil)
		roles = session.Roles
	} else {
		session, err = ReadSession(ctx, db, id)
		if err == nil {
			roles, err = captureStartRoles(ctx, db, node, draft)
		}
	}
	if err != nil {
		return work, nil, err
	}
	baseline := session
	executionRevision := !reflect.DeepEqual(config, session.Config) || !reflect.DeepEqual(roles, session.Roles)
	if executionRevision {
		// The queue captures a session revision by foreign key. Install the
		// execution revision only inside this transaction and restore the
		// conversation settings before publishing it.
		session.Config, session.Roles = config, roles
		revised, _, err := reviseSession(ctx, db, session)
		if err != nil {
			return work, nil, err
		}
		session = revised.Data.(protocol.Session)
	}
	message := protocol.DefaultConversationInput()
	message.Text = work.Title
	if work.Message != "" {
		message.Text += "\n\n" + work.Message
	}
	if len(work.AcceptanceCriteria) != 0 {
		message.Text += "\n\nAcceptance criteria:\n- " + strings.Join(work.AcceptanceCriteria, "\n- ")
	}
	if err := validateAgentInput(message); err != nil {
		return work, nil, err
	}
	settings, err := captureTurnSettings(ctx, db, node, session, protocol.ConversationRunKindTask)
	if err != nil {
		return work, nil, err
	}
	if err := captureDiscussionSpeakers(ctx, db, node, session, message, "", false, &settings); err != nil {
		return work, nil, err
	}
	settings.turn.InputSpeaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerSystem, ID: "system:project-task"}
	settings.turnOrigin = &protocol.TurnOrigin{
		Module:         projectTasksModuleID,
		Label:          "Project task",
		TaskPermission: settings.turn.Config.Permission,
	}
	turn, err := insertAgentTurn(ctx, db, caller, request, session, settings, true)
	if err != nil {
		return work, nil, err
	}
	// The request identifies a card; the durable queue must retain the exact
	// input selected at admission rather than dereferencing a mutable card.
	body, err := encode(message)
	if err != nil {
		return work, nil, err
	}
	if _, err := db.ExecContext(ctx, "UPDATE agent_runs SET input=?2 WHERE turn=?1", turn.ID.String(), body); err != nil {
		return work, nil, err
	}
	if executionRevision {
		baseline.Revision = session.Revision
		if _, _, err := reviseSession(ctx, db, baseline); err != nil {
			return work, nil, err
		}
	}
	work.Worktree, work.Session, work.Turn = session.Worktree, &session.ID, &turn.ID
	work.Role, work.Team, work.Mode, work.Permission = input.Role, input.Team, turn.Config.Mode, turn.Config.Permission
	work.UpdatedAt = now.UnixMilli()
	work, err = BindProjectTaskTurn(ctx, db, work)
	if err != nil {
		return work, nil, err
	}
	session, err = ReadSession(ctx, db, session.ID)
	return work, append(events,
		protocol.Event{Kind: "task_started", Data: protocol.EventTaskStartedPayload{Session: &session, Turn: turn}},
		ProjectTaskChanged(work.Project)), err
}
