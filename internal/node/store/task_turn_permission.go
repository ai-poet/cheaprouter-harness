package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/google/uuid"
)

const projectTasksModuleID = "project-tasks"

// taskTurnIdempotencyNamespace derives deterministic request IDs for
// idempotency-keyed module turns without adding a separate table.
var taskTurnIdempotencyNamespace = uuid.MustParse("8f6d2c1e-4b3a-5f20-9a14-7c5e3b1d2f09")

// Only this Store entry point can supply the policy to the shared admission
// transaction. In particular neither the caller's origin nor the queue_turn
// command carries the authority to stamp it.
type taskTurnPermissionKey struct{}

// QueueTaskModuleTurn admits a policy-bound task turn under the session's
// permission ceiling without modifying the shared session revision.
func QueueTaskModuleTurn(ctx context.Context, db *sql.Conn, node protocol.NodeID, moduleID string, sessionID protocol.SessionID, message protocol.ConversationInput, origin protocol.TurnOrigin, key string, autoStart bool, permission protocol.Permission, now time.Time) (protocol.TurnID, []protocol.Event, error) {
	ctx = context.WithValue(ctx, taskTurnPermissionKey{}, permission)
	return queueSessionModuleTurn(ctx, db, node, moduleID, sessionID, message, origin, key, autoStart, now)
}

// queueSessionModuleTurn admits a module-originated turn on an existing local
// session. Caller-supplied TurnOrigin.Module and TurnOrigin.TaskPermission are
// never trusted; TaskPermission is stamped only through QueueTaskModuleTurn.
func queueSessionModuleTurn(ctx context.Context, db *sql.Conn, node protocol.NodeID, moduleID string, sessionID protocol.SessionID, message protocol.ConversationInput, origin protocol.TurnOrigin, key string, autoStart bool, now time.Time) (protocol.TurnID, []protocol.Event, error) {
	if moduleID == "" {
		return protocol.TurnID{}, nil, fault(protocol.ErrorCodePermissionDenied, "module turn requires a registered module")
	}
	if err := validateAgentInput(message); err != nil {
		return protocol.TurnID{}, nil, err
	}
	taskPermission, bound := ctx.Value(taskTurnPermissionKey{}).(protocol.Permission)

	reqID := protocol.NewRequestID()
	if key != "" {
		reqID = protocol.RequestID(uuid.NewSHA1(taskTurnIdempotencyNamespace, []byte(moduleID+"\x00"+sessionID.String()+"\x00"+key)))
		var existingText string
		err := db.QueryRowContext(ctx, "SELECT id FROM turns WHERE session=?1 AND request=?2 AND caller=?3 LIMIT 1", sessionID.String(), reqID.String(), node[:]).Scan(&existingText)
		if err == nil {
			existingTurn, parseErr := protocol.ParseTurnID(existingText)
			if parseErr != nil {
				return protocol.TurnID{}, nil, parseErr
			}
			if bound {
				run, rerr := ReadAgentRun(ctx, db, existingTurn)
				if rerr != nil {
					return protocol.TurnID{}, nil, rerr
				}
				if run.TurnOrigin == nil || run.TurnOrigin.TaskPermission == "" {
					return protocol.TurnID{}, nil, fault(protocol.ErrorCodeConflict, "idempotency key already admitted an unbound turn")
				}
			}
			return existingTurn, nil, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return protocol.TurnID{}, nil, err
		}
	}

	session, err := ReadSession(ctx, db, sessionID)
	if err != nil {
		return protocol.TurnID{}, nil, err
	}
	if bound {
		if err := validateTaskTurnSession(session, taskPermission); err != nil {
			return protocol.TurnID{}, nil, err
		}
	}
	if err := validateAgentReferences(ctx, db, session, message, nil); err != nil {
		return protocol.TurnID{}, nil, err
	}
	settings, err := captureTurnSettings(ctx, db, node, session, protocol.ConversationRunKindTask)
	if err != nil {
		return protocol.TurnID{}, nil, err
	}
	sanitized := protocol.TurnOrigin{
		Module: moduleID,
		Label:  origin.Label,
	}
	if len(origin.Locales) > 0 {
		sanitized.Locales = maps.Clone(origin.Locales)
	}
	if bound {
		sanitized.TaskPermission = taskPermission
		settings.turn.Config.Permission = taskPermission
		if err := validateConfig(ctx, db, node, settings.turn.Config); err != nil {
			return protocol.TurnID{}, nil, err
		}
	}
	settings.turnOrigin = &sanitized

	payload := protocol.CommandQueueTurnPayload{
		Session:          sessionID,
		ExpectedRevision: session.Revision,
		Message:          message,
	}
	request := protocol.NewRequest(node, protocol.Command{Kind: "queue_turn", Data: &payload})
	request.ID = reqID
	requestBody, err := encode(request)
	if err != nil {
		return protocol.TurnID{}, nil, err
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO requests(caller,id,body,status) VALUES(?1,?2,?3,'completed')", node[:], request.ID.String(), requestBody); err != nil {
		return protocol.TurnID{}, nil, err
	}
	turn, err := insertAgentTurn(ctx, db, node, request, session, settings, autoStart)
	if err != nil {
		return protocol.TurnID{}, nil, err
	}
	inputBody, err := encode(message)
	if err != nil {
		return protocol.TurnID{}, nil, err
	}
	if _, err := db.ExecContext(ctx, "UPDATE agent_runs SET input=?2 WHERE turn=?1", turn.ID.String(), inputBody); err != nil {
		return protocol.TurnID{}, nil, err
	}
	if err := bindAgentAttachments(ctx, db, turn.ID, session.Worktree, message.Attachments); err != nil {
		return protocol.TurnID{}, nil, err
	}
	activity, err := readActivity(ctx, db, sessionID)
	if err != nil {
		return protocol.TurnID{}, nil, err
	}
	_ = now
	return turn.ID, []protocol.Event{{Kind: "turn_queued", Data: protocol.EventTurnQueuedPayload{Activity: &activity, Turn: turn}}}, nil
}

// GuideTaskModuleTurn delivers mid-flight guidance to the active running task
// turn of sessionID under the provider's permission ceiling. If no eligible
// task turn is currently running, it falls back to queueing a policy-bound
// follow-up turn.
func GuideTaskModuleTurn(ctx context.Context, db *sql.Conn, node protocol.NodeID, moduleID string, sessionID protocol.SessionID, message protocol.ConversationInput, origin protocol.TurnOrigin, key string, permission protocol.Permission, now time.Time) (turnID, recipient protocol.TurnID, guided bool, queue protocol.ConversationQueue, runs []protocol.ConversationRun, events []protocol.Event, err error) {
	session, err := ReadSession(ctx, db, sessionID)
	if err != nil {
		return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, err
	}
	if err := validateTaskTurnSession(session, permission); err != nil {
		return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, err
	}
	active, err := readBodies[protocol.ConversationRun](ctx, db, "SELECT a.body FROM agent_runs a JOIN turns t ON t.id=a.turn WHERE t.session=?1 AND json_extract(a.body,'$.status')='running' ORDER BY a.rowid DESC LIMIT 1", sessionID.String())
	if err != nil {
		return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, err
	}
	if len(active) == 1 && active[0].Kind == protocol.ConversationRunKindTask && !active[0].Notice {
		target := active[0]
		checker := newGuidanceConsumability(target)
		ceiling, eligible, err := checker.taskCeiling(ctx, db)
		if err != nil {
			return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, err
		}
		if eligible {
			if !allowsTaskTurnPermission(ceiling, permission) {
				return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, fault(protocol.ErrorCodePermissionDenied, "guidance permission exceeds running task turn")
			}
			admitted, admitEvents, err := QueueTaskModuleTurn(ctx, db, node, moduleID, sessionID, message, origin, key, false, permission, now)
			if err != nil {
				return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, err
			}
			// Idempotent replay produces no new events.
			if len(admitEvents) == 0 {
				return admitted, target.Turn, true, protocol.ConversationQueue{}, nil, nil, nil
			}
			if gerr := tagGuidanceInternal(ctx, db, admitted, target.Turn, true); gerr != nil {
				return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, gerr
			}
			var changed []protocol.ConversationRun
			if r, rerr := ReadAgentRun(ctx, db, admitted); rerr == nil {
				changed = append(changed, r)
			}
			q, qerr := ReadQueue(ctx, db, sessionID)
			if qerr != nil {
				return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, qerr
			}
			allEvents := append([]protocol.Event(nil), admitEvents...)
			if actEvents, aerr := activityEvent(ctx, db, sessionID); aerr == nil {
				allEvents = append(allEvents, actEvents...)
			}
			return admitted, target.Turn, true, q, changed, allEvents, nil
		}
	}
	admitted, admitEvents, err := QueueTaskModuleTurn(ctx, db, node, moduleID, sessionID, message, origin, key, true, permission, now)
	if err != nil {
		return protocol.TurnID{}, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, nil, err
	}
	return admitted, protocol.TurnID{}, false, protocol.ConversationQueue{}, nil, admitEvents, nil
}

// A task policy can restrict the session or card ceiling, never elevate it.
func allowsTaskTurnPermission(ceiling, requested protocol.Permission) bool {
	return protocol.ProjectTaskPermissionAllowed(ceiling, requested)
}

func validateTaskTurnSession(session protocol.Session, permission protocol.Permission) error {
	// Project-scoped Bot/Team sessions back project_task_cards; standalone
	// (projectless) directory discussions cannot execute task policy turns.
	standaloneDirectory := session.Project == nil && session.Association.IsDirectoryDiscussion()
	if session.Archived || standaloneDirectory || session.Profile != nil || session.Delegation != nil || !allowsTaskTurnPermission(session.Config.Permission, permission) {
		return fault(protocol.ErrorCodePermissionDenied, "task policy requires a local execution session with sufficient permission")
	}
	return nil
}

// CheckTaskTurnPermission runs before model creation. It verifies that the
// admitted turn's execution permission still matches its stamped TurnOrigin
// and stays within the live card or session permission ceiling.
func CheckTaskTurnPermission(ctx context.Context, db *sql.Conn, inv *AgentInvocation) error {
	origin := inv.Run.TurnOrigin
	if origin == nil || origin.Module == "" || origin.TaskPermission == "" {
		return fault(protocol.ErrorCodePermissionDenied, "missing task policy origin")
	}
	permission := origin.TaskPermission
	if inv.Turn.Config.Permission != permission || inv.Session.Config.Permission != permission {
		return fault(protocol.ErrorCodePermissionDenied, "task execution permission does not match the admitted turn")
	}
	session, err := ReadSession(ctx, db, inv.Session.ID)
	if err != nil {
		return err
	}
	// A card-bound turn in project_task_cards runs under its card's explicit
	// permission grant while the session baseline remains PermissionAsk.
	card, err := readProjectTaskCardByTurn(ctx, db, inv.Run.Turn)
	if err != nil {
		return err
	}
	if card != nil {
		if session.Archived || session.Profile != nil || session.Delegation != nil ||
			card.Session == nil || *card.Session != inv.Session.ID ||
			!allowsTaskTurnPermission(card.Permission, permission) {
			return fault(protocol.ErrorCodePermissionDenied, "task policy exceeds its bound project task card")
		}
		return nil
	}
	return validateTaskTurnSession(session, permission)
}
