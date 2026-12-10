package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestSmartApprovalFeatureFlagAndWorkspacePolicy(t *testing.T) {
	t.Parallel()
	storage, node, session, turn, now := agentHistoryFixture(t, protocol.WorkModeCode)

	if SmartApprovalEnabled(context.Background()) {
		t.Fatal("SmartApprovalEnabled must default to false")
	}
	if !SmartApprovalEnabled(WithSmartApproval(context.Background(), true)) {
		t.Fatal("WithSmartApproval(true) did not enable flag")
	}
	if SmartApprovalEnabled(WithSmartApproval(WithSmartApproval(context.Background(), true), false)) {
		t.Fatal("WithSmartApproval(false) did not override flag to off")
	}

	ctxOff := t.Context()
	ctxOn := WithSmartApproval(ctxOff, true)

	// 1. Admission validation: flag OFF rejects PermissionSmart; flag ON accepts it;
	// unknown enum is always rejected regardless of flag.
	err := storage.Node.Write(ctxOff, func(db *sql.Conn) error {
		cfg := session.Config
		cfg.Permission = protocol.PermissionSmart
		var fault *protocol.Fault
		if err := validateConfig(ctxOff, db, node, cfg); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodePermissionDenied {
			return fmt.Errorf("validateConfig(smart, flag=off) = %v, want permission_denied", err)
		}
		if err := validateConfig(ctxOn, db, node, cfg); err != nil {
			return fmt.Errorf("validateConfig(smart, flag=on) failed: %w", err)
		}
		cfg.Permission = protocol.Permission("future_auto")
		fault = nil
		if err := validateConfig(ctxOn, db, node, cfg); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodeInvalidRequest {
			return fmt.Errorf("validateConfig(unknown, flag=on) = %v, want invalid_request", err)
		}

		// Update stored session revision config to PermissionSmart to test both flag
		// ON and OFF workspace approval behavior on an existing stored turn.
		if _, err := db.ExecContext(ctxOff, `UPDATE session_revisions SET config = json_set(config, '$.permission', 'smart') WHERE session = ?1`, session.ID.String()); err != nil {
			return err
		}

		beginOp := func(ctx context.Context, callID string, op protocol.ToolOperation) (protocol.ConversationApproval, error) {
			opCopy := op
			binding := &ApprovalBinding{Tool: string(op), Operation: &opCopy}
			args := []byte(`{"path":"note.txt"}`)
			rec := canonical.NewRecord(turn, "message", ptr(canonical.NewMessage(canonical.Assistant, canonical.Block{
				Index: 0, Kind: "tool_request", Data: &canonical.ToolRequest{ID: callID, Name: binding.Tool, Arguments: args},
			})), now)
			rec.Provenance.Author = "sailry"
			if _, _, err := AppendCanonical(ctx, db, session.ID, rec); err != nil {
				return protocol.ConversationApproval{}, err
			}
			val, _, err := BeginApproval(ctx, db, turn, canonical.ToolIdentity{ID: &callID, Name: binding.Tool, Arguments: args}, binding, now)
			if err != nil {
				return val, err
			}
			return ConfigureWorkspaceApproval(ctx, db, turn, val, op, protocol.Command{Kind: string(op)}, nil)
		}

		// Flag OFF: even a stored PermissionSmart turn must NOT auto-approve file writes.
		writeOff, err := beginOp(ctxOff, "call-write-off", protocol.ToolOperationWriteFile)
		if err != nil {
			return err
		}
		if writeOff.State != protocol.ConversationApprovalStatePending || writeOff.Source != protocol.ConversationApprovalSourceUser {
			return fmt.Errorf("flag=off WriteFile under smart = (%s, %s), want (pending, user)", writeOff.State, writeOff.Source)
		}

		// Flag ON: reversible file edits auto-approve under Project source.
		for _, op := range []protocol.ToolOperation{
			protocol.ToolOperationWriteFile,
			protocol.ToolOperationEditFile,
			protocol.ToolOperationEditNotebook,
			protocol.ToolOperationApplyChanges,
			protocol.ToolOperationCreateDirectory,
		} {
			got, err := beginOp(ctxOn, "call-on-"+string(op), op)
			if err != nil {
				return err
			}
			if got.State != protocol.ConversationApprovalStateApproved || got.Source != protocol.ConversationApprovalSourceProject {
				return fmt.Errorf("flag=on %s under smart = (%s, %s), want (approved, project)", op, got.State, got.Source)
			}
		}

		// Flag ON: destructive file operations (DeleteFile, MoveFile) MUST remain pending!
		for _, op := range []protocol.ToolOperation{protocol.ToolOperationDeleteFile, protocol.ToolOperationMoveFile} {
			got, err := beginOp(ctxOn, "call-destructive-"+string(op), op)
			if err != nil {
				return err
			}
			if got.State != protocol.ConversationApprovalStatePending || got.Source != protocol.ConversationApprovalSourceUser {
				return fmt.Errorf("flag=on destructive %s under smart = (%s, %s), want (pending, user)", op, got.State, got.Source)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSmartApprovalWaitingNoticeSuppressionAndFallback(t *testing.T) {
	t.Parallel()
	storage, node, session, turn, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctxOff := t.Context()
	ctxOn := WithSmartApproval(ctxOff, true)

	err := storage.Node.Write(ctxOff, func(db *sql.Conn) error {
		// Mark session and turn as PermissionSmart and associate a running dispatch job
		// (dispatched turns normally create durable waiting notices).
		if _, err := db.ExecContext(ctxOff, `UPDATE session_revisions SET config = json_set(config, '$.permission', 'smart') WHERE session = ?1`, session.ID.String()); err != nil {
			return err
		}
		admitted := protocol.DefaultQueuedTurn()
		admitted.ID, admitted.Kind, admitted.Revision = turn, protocol.ConversationRunKindTask, 1
		admitted.Config.Mode, admitted.Config.Permission = protocol.WorkModeCode, protocol.PermissionSmart
		output := protocol.Output{Kind: "queued_turn", Data: admitted}
		result, err := encode(protocol.Result[protocol.Output, protocol.Fault]{Ok: &output})
		if err != nil {
			return err
		}
		reqID := protocol.NewRequestID()
		if _, err := db.ExecContext(ctxOff, "INSERT INTO requests(caller,id,body,status,result) VALUES(?1,?2,X'6E756C6C','completed',?3)", node[:], reqID.String(), string(result)); err != nil {
			return err
		}
		running := protocol.DefaultDispatchJob()
		running.ID, running.Handler, running.Queue, running.Request, running.Status = protocol.NewJobID(), "nightly", "default", reqID, protocol.DispatchStatusRunning
		jobBody, err := encode(running)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctxOff, "INSERT INTO dispatch_jobs(id,package,queue,status,body,callback,reference) VALUES(?1,'scheduled-tasks','default','running',?2,X'6E756C6C',X'6E756C6C')", running.ID.String(), jobBody); err != nil {
			return err
		}
		approvalID := protocol.NewApprovalID()
		if _, err := db.ExecContext(ctxOff, `INSERT INTO agent_approvals(id,turn,call,body,binding,request,claimed) VALUES(?1,?2,'call-1','{"state":"pending"}',X'6E756C6C','',0)`, approvalID.String(), turn.String()); err != nil {
			return err
		}

		// With flag ON, automatic waitingNotice suppresses the warning notice while
		// Smart pre-review is running.
		if _, err := activityEvent(ctxOn, db, session.ID); err != nil {
			return err
		}
		all, err := ReadNotifications(ctxOn, db)
		if err != nil {
			return err
		}
		if len(all) != 0 {
			return fmt.Errorf("flag=on smart waitingNotice unexpectedly emitted %d notices: %+v", len(all), all)
		}

		// Manual fallback explicitly raises one durable warning notice and deduplicates repeats.
		ev1, err := NotifyWaitingApproval(ctxOn, db, session.ID, turn, now)
		if err != nil {
			return err
		}
		if len(ev1) != 1 || ev1[0].Kind != "notification_changed" {
			return fmt.Errorf("NotifyWaitingApproval events = %+v, want 1 notification_changed", ev1)
		}
		ev2, err := NotifyWaitingApproval(ctxOn, db, session.ID, turn, now.Add(time.Second))
		if err != nil {
			return err
		}
		if len(ev2) != 0 {
			return fmt.Errorf("second NotifyWaitingApproval duplicated notice: %+v", ev2)
		}

		// Settling the approval marks the fallback notice finished and read.
		if _, err := db.ExecContext(ctxOn, `UPDATE agent_approvals SET body='{"state":"approved"}' WHERE id=?1`, approvalID.String()); err != nil {
			return err
		}
		if _, err := activityEvent(ctxOn, db, session.ID); err != nil {
			return err
		}
		all, err = ReadNotifications(ctxOn, db)
		if err != nil {
			return err
		}
		if len(all) != 1 || !all[0].Read {
			return fmt.Errorf("settled fallback notice = %+v, want 1 read notice", all)
		}

		// With flag OFF, waitingNotice restores normal durable warning behavior on a new pending approval.
		// ReadNotifications returns newest first (highest sequence at index 0).
		approvalID2 := protocol.NewApprovalID()
		if _, err := db.ExecContext(ctxOff, `INSERT INTO agent_approvals(id,turn,call,body,binding,request,claimed) VALUES(?1,?2,'call-2','{"state":"pending"}',X'6E756C6C','',0)`, approvalID2.String(), turn.String()); err != nil {
			return err
		}
		if _, err := activityEvent(ctxOff, db, session.ID); err != nil {
			return err
		}
		all, err = ReadNotifications(ctxOff, db)
		if err != nil {
			return err
		}
		if len(all) != 2 || all[0].Content.Kind != protocol.NotificationKindWarning || all[0].Read {
			return fmt.Errorf("flag=off waitingNotice did not restore unread warning: %+v", all)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSmartPermissionDelegationAndTaskCeilingFailClosed(t *testing.T) {
	t.Parallel()
	cfg := func(p protocol.Permission) protocol.SessionConfig {
		c := protocol.DefaultSessionConfig()
		c.Mode = protocol.WorkModeCode
		c.Permission = p
		return c
	}
	if !allowsTaskTurnPermission(protocol.PermissionSmart, protocol.PermissionProject) || !withinSessionPermissions(cfg(protocol.PermissionSmart), cfg(protocol.PermissionProject)) {
		t.Fatal("Smart ceiling must allow Project")
	}
	if allowsTaskTurnPermission(protocol.PermissionSmart, protocol.PermissionFull) || withinSessionPermissions(cfg(protocol.PermissionSmart), cfg(protocol.PermissionFull)) {
		t.Fatal("Smart ceiling must not allow Full")
	}
	if allowsTaskTurnPermission(protocol.PermissionProject, protocol.PermissionSmart) || withinSessionPermissions(cfg(protocol.PermissionProject), cfg(protocol.PermissionSmart)) {
		t.Fatal("Project ceiling must not allow Smart")
	}
	if allowsTaskTurnPermission(protocol.Permission("future_auto"), protocol.PermissionAsk) || withinSessionPermissions(cfg(protocol.Permission("future_auto")), cfg(protocol.PermissionAsk)) {
		t.Fatal("unknown ceiling must fail closed")
	}
	if allowsTaskTurnPermission(protocol.PermissionFull, protocol.Permission("future_auto")) || withinSessionPermissions(cfg(protocol.PermissionFull), cfg(protocol.Permission("future_auto"))) {
		t.Fatal("unknown requested permission must fail closed")
	}
}

func TestProjectTaskSmartPermissionFeatureFlag(t *testing.T) {
	t.Parallel()
	storage, node, base, _, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctxOff := t.Context()
	ctxOn := WithSmartApproval(ctxOff, true)

	err := storage.Node.Write(ctxOff, func(db *sql.Conn) error {
		cfg := base.Config
		cfg.Permission = protocol.PermissionFull
		out, _, err := createSession(ctxOff, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Config: &cfg})
		if err != nil {
			return err
		}
		sid := out.Data.(protocol.Session).ID
		msg := protocol.DefaultConversationInput()
		msg.Text = "Run bounded check"
		origin := protocol.TurnOrigin{Label: "Smart task"}

		// Flag OFF: QueueTaskModuleTurn and startProjectWorkConfig both reject PermissionSmart.
		var fault *protocol.Fault
		if _, _, err := QueueTaskModuleTurn(ctxOff, db, node, "fixture-smart", sid, msg, origin, "smart-off", true, protocol.PermissionSmart, now); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodePermissionDenied {
			return fmt.Errorf("QueueTaskModuleTurn(smart, flag=off) = %v, want permission_denied", err)
		}
		smartPerm := protocol.PermissionSmart
		fault = nil
		if _, err := startProjectWorkConfig(ctxOff, db, protocol.ConversationStart{Config: &cfg}, protocol.StartProjectTaskInput{Permission: &smartPerm}); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodePermissionDenied {
			return fmt.Errorf("startProjectWorkConfig(smart, flag=off) = %v, want permission_denied", err)
		}

		// Flag ON: both accept PermissionSmart and stamp TaskPermission cleanly.
		gotCfg, err := startProjectWorkConfig(ctxOn, db, protocol.ConversationStart{Config: &cfg}, protocol.StartProjectTaskInput{Permission: &smartPerm})
		if err != nil || gotCfg.Permission != protocol.PermissionSmart {
			return fmt.Errorf("startProjectWorkConfig(smart, flag=on) = %+v, %v", gotCfg, err)
		}
		turnID, _, err := QueueTaskModuleTurn(ctxOn, db, node, "fixture-smart", sid, msg, origin, "smart-on", true, protocol.PermissionSmart, now)
		if err != nil {
			return fmt.Errorf("QueueTaskModuleTurn(smart, flag=on) failed: %w", err)
		}
		run, err := ReadAgentRun(ctxOn, db, turnID)
		if err != nil || run.TurnOrigin == nil || run.TurnOrigin.TaskPermission != protocol.PermissionSmart {
			return fmt.Errorf("smart task run origin = %+v, %v", run.TurnOrigin, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
