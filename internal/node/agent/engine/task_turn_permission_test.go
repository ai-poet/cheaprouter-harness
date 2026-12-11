package engine

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestUnconsumableGuidanceDoesNotLivelockForegroundChild(t *testing.T) {
	t.Parallel()
	const answer = "Completed child result despite unconsumable guidance"
	f, parent := delegationFixture(t, &scriptedModel{scripts: []script{response(text(answer), finish())}})
	spawn := saveDelegationCall(t, f, parent, "foreground", false)
	result := f.r.spawnChild(parent, spawn, spawn.Arguments)
	if result.Failure != nil {
		t.Fatal(result.Failure)
	}
	f.r.workers.Wait()
	child := parent.foreground[0]
	if err := f.db.Node.Write(f.ctx, func(db *sql.Conn) error {
		_, err := store.ReleaseChildren(f.ctx, db, parent.inv.Run.Turn, []protocol.TurnID{child.turn})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	child.released = true
	f.start()
	f.waitRun(child.turn, protocol.ConversationStatusCompleted)

	// Simulate a legacy/corrupted DB state where a policy-bound guidance row in
	// agent_pending points at a running ordinary parent turn that cannot consume it.
	if err := f.db.Node.Write(f.ctx, func(db *sql.Conn) error {
		msg := protocol.DefaultConversationInput()
		msg.Text = "Legacy unconsumable guidance"
		queuedID, _, err := store.QueueTaskModuleTurn(f.ctx, db, f.node, "fixture-policy", parent.inv.Session.ID, msg, protocol.TurnOrigin{Label: "Steer"}, "legacy-unconsumable", false, protocol.PermissionAsk, f.r.clock.Now())
		if err != nil {
			return err
		}
		_, err = db.ExecContext(f.ctx, "UPDATE agent_pending SET recipient=?2 WHERE turn=?1", queuedID.String(), parent.inv.Run.Turn.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var pending bool
	if err := f.db.Node.Read(f.ctx, func(db *sql.Conn) error {
		var err error
		pending, err = store.PendingGuidance(f.ctx, db, parent.inv.Run.Turn)
		return err
	}); err != nil || pending {
		t.Fatalf("PendingGuidance(unconsumable) = (%v, %v), want (false, nil)", pending, err)
	}

	args, _ := json.Marshal(map[string]any{"session": child.session})
	wait := f.r.waitChild(parent, canonical.ToolRequest{ID: "wait", Name: "wait_agent", Arguments: args})
	value, ok := wait.Value.(map[string]any)
	if wait.Failure != nil || !ok || value["guidance_pending"] == true || value["status"] != protocol.ConversationStatusCompleted {
		t.Fatalf("waitChild returned %+v, want completed child without guidance_pending", wait)
	}
	if resp, ok := value["response"].(*string); !ok || resp == nil || *resp != answer {
		t.Fatalf("waitChild response = %#v, want %q", value["response"], answer)
	}

	parent.timeline = newTimeline(f.r.clock)
	delivered, err := f.r.foregroundStep(parent)
	if err != nil || !delivered {
		t.Fatalf("foregroundStep with unconsumable guidance = (%v, %v), want (true, nil)", delivered, err)
	}
}

func TestTaskTurnPermissionRejectedBeforeModelOnRevocation(t *testing.T) {
	t.Parallel()
	model := &scriptedModel{scripts: []script{response(text("should not run"), finish())}}
	f := newFixture(t, model)

	// Elevate session to PermissionFull first, admit a policy-bound PermissionProject turn,
	// then revoke the session back down to PermissionAsk before starting the engine.
	cfg := f.session.Config
	cfg.Permission = protocol.PermissionFull
	out := f.command("set_session_config", &protocol.CommandSetSessionConfigPayload{
		Session: f.session.ID, ExpectedRevision: f.session.Revision, Config: cfg,
	})
	f.session = out.Data.(protocol.Session)

	var turnID protocol.TurnID
	if err := f.db.Node.Write(f.ctx, func(db *sql.Conn) error {
		msg := protocol.DefaultConversationInput()
		msg.Text = "Run under task permission ceiling"
		var err error
		turnID, _, err = store.QueueTaskModuleTurn(f.ctx, db, f.node, "fixture-policy", f.session.ID, msg, protocol.TurnOrigin{Label: "Policy"}, "engine-revoke", true, protocol.PermissionProject, f.r.clock.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	cfg.Permission = protocol.PermissionAsk
	f.command("set_session_config", &protocol.CommandSetSessionConfigPayload{
		Session: f.session.ID, ExpectedRevision: f.session.Revision, Config: cfg,
	})

	f.start()
	run := f.waitRun(turnID, protocol.ConversationStatusFailed)
	if run.Error == nil || run.Error.Code != protocol.ErrorCodePermissionDenied {
		t.Fatalf("revoked task turn error = %+v, want permission_denied", run.Error)
	}
	if model.count() != 0 {
		t.Fatalf("model was called %d times despite revoked task turn permission, want 0", model.count())
	}
}
