package store

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestProjectTaskTurnPermissionCapture(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		const module = "fixture-policy"
		cfg := base.Config
		cfg.Permission = protocol.PermissionFull
		out, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Config: &cfg})
		if err != nil {
			return err
		}
		sid := out.Data.(protocol.Session).ID
		before, err := ReadSession(ctx, db, sid)
		if err != nil {
			return err
		}

		msg := protocol.DefaultConversationInput()
		msg.Text = "Continue the task"
		// Caller-supplied Module and TaskPermission must never be trusted.
		origin := protocol.TurnOrigin{Module: "spoofed", Label: "Continue", TaskPermission: protocol.PermissionFull}
		queue := func(key string, p protocol.Permission, ready bool) (protocol.TurnID, []protocol.Event, error) {
			return QueueTaskModuleTurn(ctx, db, node, module, sid, msg, origin, key, ready, p, now)
		}

		id, events, err := queue("first", protocol.PermissionProject, true)
		if err != nil || len(events) != 1 || events[0].Kind != "turn_queued" || events[0].Data.(protocol.EventTurnQueuedPayload).Turn.Config.Permission != protocol.PermissionProject {
			return fmt.Errorf("admission: %+v %v", events, err)
		}
		// Idempotent replay must return the existing turn without re-elevating permission.
		dup, events, err := queue("first", protocol.PermissionFull, true)
		if err != nil || dup != id || len(events) != 0 {
			return fmt.Errorf("retry: %v %+v %v", dup, events, err)
		}

		inv, _, err := ClaimNext(ctx, db, now)
		if err != nil || inv == nil || inv.Run.Turn != id || inv.Run.TurnOrigin == nil || inv.Run.TurnOrigin.Module != module || inv.Run.TurnOrigin.TaskPermission != protocol.PermissionProject {
			return fmt.Errorf("claimed invocation: %+v %v", inv, err)
		}
		if inv.Turn.Config.Permission != protocol.PermissionProject || inv.Session.Config.Permission != protocol.PermissionProject {
			return fmt.Errorf("claimed permissions: turn=%q session=%q, want %q", inv.Turn.Config.Permission, inv.Session.Config.Permission, protocol.PermissionProject)
		}
		if err := CheckTaskTurnPermission(ctx, db, inv); err != nil {
			return err
		}

		// Policy-bound queued turns reject ordinary tagGuidance and edit_queued_turn.
		bound, _, err := queue("second", protocol.PermissionAsk, false)
		if err != nil {
			return err
		}
		if err := tagGuidance(ctx, db, bound, id); !projectTaskFault(err, protocol.ErrorCodeConflict) {
			return fmt.Errorf("ordinary guidance on bound turn = %v, want conflict", err)
		}
		queued, err := readQueuedMessage(ctx, db, bound)
		if err != nil {
			return err
		}
		edit := protocol.NewRequest(node, protocol.Command{Kind: "edit_queued_turn", Data: &protocol.CommandEditQueuedTurnPayload{Turn: bound, ExpectedRevision: queued.Revision, Message: msg}})
		if _, _, err := executeQueueCommand(ctx, db, node, edit, now); !projectTaskFault(err, protocol.ErrorCodePermissionDenied) {
			return fmt.Errorf("edit on bound queued turn = %v, want permission_denied", err)
		}

		// Ordinary module turn strips caller-spoofed TaskPermission and conflicts if reused by QueueTaskModuleTurn.
		legacy, _, err := queueSessionModuleTurn(ctx, db, node, module, sid, msg, origin, "ordinary", false, now)
		if err != nil {
			return err
		}
		run, err := ReadAgentRun(ctx, db, legacy)
		if err != nil || run.TurnOrigin == nil || run.TurnOrigin.Module != module || run.TurnOrigin.TaskPermission != "" {
			return fmt.Errorf("ordinary run trusted caller stamp: %+v %v", run, err)
		}
		if err := tagGuidance(ctx, db, legacy, id); !projectTaskFault(err, protocol.ErrorCodeConflict) {
			return fmt.Errorf("ordinary guidance targeting policy turn = %v, want conflict", err)
		}
		if _, _, err := queue("ordinary", protocol.PermissionAsk, false); !projectTaskFault(err, protocol.ErrorCodeConflict) {
			return fmt.Errorf("unbound receipt accepted by QueueTaskModuleTurn: %v", err)
		}

		// Shared session revision and permission remain unchanged.
		after, err := ReadSession(ctx, db, sid)
		if err != nil || after.Revision != before.Revision || after.Config.Permission != protocol.PermissionFull {
			return fmt.Errorf("shared session changed: %+v %v", after, err)
		}

		// Lowering live session permission invalidates running policy turn and blocks elevated admission.
		after.Config.Permission = protocol.PermissionAsk
		if _, _, err := reviseSession(ctx, db, after); err != nil {
			return err
		}
		if err := CheckTaskTurnPermission(ctx, db, inv); !projectTaskFault(err, protocol.ErrorCodePermissionDenied) {
			return fmt.Errorf("revoked session accepted: %v", err)
		}
		if _, _, err := queue("third", protocol.PermissionProject, false); !projectTaskFault(err, protocol.ErrorCodePermissionDenied) {
			return fmt.Errorf("elevated admission accepted: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectTaskGuideTurnConsumabilityOnSingleCardTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	projectPath := t.TempDir()
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		const module = "fixture-policy"
		project, err := projectTaskFixtureProject(ctx, db, projectPath)
		if err != nil {
			return err
		}

		// 1. Initial card-bound project task turn (single table project_task_cards)
		// without TurnOrigin still accepts policy-bound guidance within its ceiling.
		cfg := base.Config
		cfg.Permission = protocol.PermissionFull
		out, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Project: &project, Config: &cfg})
		if err != nil {
			return err
		}
		session := out.Data.(protocol.Session)
		work, err := projectTaskFixtureBind(ctx, db, storage, node, project, session, now)
		if err != nil {
			return err
		}
		inv1, _, err := ClaimNext(ctx, db, now.Add(time.Second))
		if err != nil || inv1 == nil || inv1.Run.Turn != *work.Turn {
			return fmt.Errorf("claim card turn: inv=%+v err=%v", inv1, err)
		}
		if inv1.Run.TurnOrigin != nil {
			return fmt.Errorf("expected fixture bind turn without TurnOrigin, got %+v", inv1.Run.TurnOrigin)
		}

		// Guidance exceeding session/card ceiling must fail; guidance within ceiling must attach and be consumed.
		steer := protocol.DefaultConversationInput()
		steer.Text = "Focus on single-table board semantics"
		guidedID, recipient, guided, _, _, _, err := GuideTaskModuleTurn(ctx, db, node, module, session.ID, steer, protocol.TurnOrigin{Label: "Steer"}, "card-steer-1", protocol.PermissionProject, now.Add(2*time.Second))
		if err != nil || !guided || recipient != inv1.Run.Turn {
			return fmt.Errorf("GuideTaskModuleTurn on card turn: id=%v recipient=%v guided=%v err=%v", guidedID, recipient, guided, err)
		}
		pending, err := PendingGuidance(ctx, db, inv1.Run.Turn)
		if err != nil || !pending {
			return fmt.Errorf("PendingGuidance(card turn) = (%v, %v), want (true, nil)", pending, err)
		}
		got, takeEvents, err := TakeGuidance(ctx, db, inv1.Run.Turn)
		if err != nil || len(got) != 1 || got[0].Turn.ID != guidedID || got[0].Message.Text != steer.Text || len(takeEvents) == 0 {
			return fmt.Errorf("TakeGuidance(card turn): got=%+v events=%d err=%v", got, len(takeEvents), err)
		}

		// 2. Attach lower-permission guidance, then finish the running Full turn BEFORE
		// consuming it; releaseGuidance must preserve the lower permission on standalone claim.
		steer2 := protocol.DefaultConversationInput()
		steer2.Text = "Continue with project permission if released"
		guided2, recipient2, wasGuided2, _, _, _, err := GuideTaskModuleTurn(ctx, db, node, module, session.ID, steer2, protocol.TurnOrigin{Label: "Steer"}, "card-steer-release", protocol.PermissionProject, now.Add(3*time.Second))
		if err != nil || !wasGuided2 || recipient2 != inv1.Run.Turn {
			return fmt.Errorf("GuideTaskModuleTurn(release): id=%v recipient=%v guided=%v err=%v", guided2, recipient2, wasGuided2, err)
		}
		if _, _, err := FinishTurn(ctx, db, inv1.Run.Turn, protocol.ConversationStatusCompleted, nil, now.Add(4*time.Second)); err != nil {
			return fmt.Errorf("finish card turn: %w", err)
		}
		inv2, _, err := ClaimNext(ctx, db, now.Add(5*time.Second))
		if err != nil || inv2 == nil || inv2.Run.Turn != guided2 {
			return fmt.Errorf("claim released guidance turn: inv=%+v err=%v", inv2, err)
		}
		if inv2.Turn.Config.Permission != protocol.PermissionProject {
			return fmt.Errorf("released turn permission = %q, want %q", inv2.Turn.Config.Permission, protocol.PermissionProject)
		}
		if inv2.Run.TurnOrigin == nil || inv2.Run.TurnOrigin.TaskPermission != protocol.PermissionProject {
			return fmt.Errorf("released turn origin = %+v, want TaskPermission=%q", inv2.Run.TurnOrigin, protocol.PermissionProject)
		}
		if err := CheckTaskTurnPermission(ctx, db, inv2); err != nil {
			return fmt.Errorf("CheckTaskTurnPermission on released turn: %w", err)
		}

		// 3. Running policy turn at PermissionProject must reject PermissionFull guidance.
		if _, _, _, _, _, _, err := GuideTaskModuleTurn(ctx, db, node, module, session.ID, steer2, protocol.TurnOrigin{Label: "Elevate"}, "elevate-steer", protocol.PermissionFull, now.Add(6*time.Second)); !projectTaskFault(err, protocol.ErrorCodePermissionDenied) {
			return fmt.Errorf("elevated guidance accepted: %v", err)
		}

		// 4. BindProjectTaskTurn rejects binding a higher-permission turn to a lower-permission card.
		card, err := CreateProjectTodo(ctx, db, protocol.NewRequestID(), protocol.CreateProjectTodoInput{Project: project, Title: "Restricted", Message: "Only ask", Human: true}, now.UnixMilli())
		if err != nil {
			return err
		}
		submitOut, err := queueFixtureCommand(ctx, db, storage, node, "submit_turn", &protocol.CommandSubmitTurnPayload{
			Session: session.ID, ExpectedRevision: session.Revision, Message: protocol.ConversationInput{Text: card.Message},
		}, now.Add(7*time.Second))
		if err != nil {
			return err
		}
		fullTurn := submitOut.Data.(protocol.QueuedTurn)
		card.Session, card.Turn, card.Worktree = &session.ID, &fullTurn.ID, session.Worktree
		card.Mode, card.Permission = fullTurn.Config.Mode, protocol.PermissionAsk
		if _, err := BindProjectTaskTurn(ctx, db, card); !projectTaskFault(err, protocol.ErrorCodePermissionDenied) {
			return fmt.Errorf("BindProjectTaskTurn allowed elevated turn: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectTaskStartStampsTurnOriginAndChecksCardCeiling(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	projectPath := t.TempDir()
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		project, err := projectTaskFixtureProject(ctx, db, projectPath)
		if err != nil {
			return err
		}
		// Seed defaults so startSessionConfig succeeds for the Bot directory session.
		defaults, err := ReadDefaults(ctx, db)
		if err != nil {
			return err
		}
		cfg := base.Config
		cfg.Permission = protocol.PermissionAsk
		defaults.Config = &cfg
		if _, err := SaveDefaults(ctx, db, node, defaults); err != nil {
			return err
		}
		role := protocol.DefaultRoleProfile()
		role.ID = protocol.NewRoleID()
		role.Key = "task-bot"
		role.Name = "Task Bot"
		role.Model = &protocol.RoleModel{Provider: base.Config.Provider, Model: base.Config.Model}
		savedRole, err := putRole(ctx, db, role, 0)
		if err != nil {
			return err
		}
		card, err := CreateProjectTodo(ctx, db, protocol.NewRequestID(), protocol.CreateProjectTodoInput{
			Project: project, Title: "Implement feature", Message: "Work on task", Human: true,
		}, now.UnixMilli())
		if err != nil {
			return err
		}
		perm := protocol.PermissionProject
		startInput := protocol.StartProjectTaskInput{
			Project:    project,
			Item:       &card.BoardItem,
			Revision:   &card.Revision,
			Role:       &protocol.RoleReference{ID: savedRole.ID, Revision: savedRole.Revision},
			Permission: &perm,
		}
		req := protocol.NewRequest(node, protocol.Command{Kind: "start_project_task", Data: &startInput})
		reqBody, err := encode(req)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO requests(caller,id,body,status) VALUES(?1,?2,?3,'admitted')", node[:], req.ID.String(), reqBody); err != nil {
			return err
		}
		work, _, err := StartProjectTask(ctx, db, node, storage.Profile, node, req, now)
		if err != nil {
			return err
		}
		if work.Turn == nil || work.Session == nil || work.Permission != protocol.PermissionProject {
			return fmt.Errorf("StartProjectTask = %+v", work)
		}
		// Session baseline remains PermissionAsk even though card turn captured PermissionProject.
		sess, err := ReadSession(ctx, db, *work.Session)
		if err != nil || sess.Config.Permission != protocol.PermissionAsk {
			return fmt.Errorf("session baseline = %+v, err=%v", sess, err)
		}
		inv, _, err := ClaimNext(ctx, db, now.Add(time.Second))
		if err != nil || inv == nil || inv.Run.Turn != *work.Turn {
			return fmt.Errorf("ClaimNext = %+v, err=%v", inv, err)
		}
		if inv.Run.TurnOrigin == nil || inv.Run.TurnOrigin.Module != projectTasksModuleID || inv.Run.TurnOrigin.TaskPermission != protocol.PermissionProject {
			return fmt.Errorf("dispatched card TurnOrigin = %+v", inv.Run.TurnOrigin)
		}
		if err := CheckTaskTurnPermission(ctx, db, inv); err != nil {
			return fmt.Errorf("CheckTaskTurnPermission on StartProjectTask card turn: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
