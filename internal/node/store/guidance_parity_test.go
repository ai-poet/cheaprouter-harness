package store

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestTakeGuidanceQueryParityIgnoresNonQueuedRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	storage, node, base, recipient, now := agentHistoryFixture(t, protocol.WorkModeCode)
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		if err := queueFixtureInput(ctx, db, base.ID, recipient, now); err != nil {
			return err
		}
		current, err := ReadSession(ctx, db, base.ID)
		if err != nil {
			return err
		}
		out, err := queueFixtureCommand(ctx, db, storage, node, "guide_turn", &protocol.CommandGuideTurnPayload{
			Recipient:        recipient,
			ExpectedRevision: current.Revision,
			Message:          protocol.ConversationInput{Text: "Stale cancelled pending row"},
		}, now)
		if err != nil {
			return err
		}
		turn := out.Data.(protocol.QueuedTurn).ID
		run, err := ReadAgentRun(ctx, db, turn)
		if err != nil {
			return err
		}
		run.Status = protocol.ConversationStatusCancelled
		if err := putAgentRun(ctx, db, run); err != nil {
			return err
		}
		pending, err := PendingGuidance(ctx, db, recipient)
		if err != nil || pending {
			return fmt.Errorf("PendingGuidance(non-queued) = (%v, %v), want (false, nil)", pending, err)
		}
		got, _, err := TakeGuidance(ctx, db, recipient)
		if err != nil || len(got) != 0 {
			return fmt.Errorf("TakeGuidance(non-queued) = (%+v, %v), want empty", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPendingGuidanceRequiresRunningRecipient(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	storage, node, base, recipient, now := agentHistoryFixture(t, protocol.WorkModeCode)
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		if err := queueFixtureInput(ctx, db, base.ID, recipient, now); err != nil {
			return err
		}
		current, err := ReadSession(ctx, db, base.ID)
		if err != nil {
			return err
		}
		if _, err := queueFixtureCommand(ctx, db, storage, node, "guide_turn", &protocol.CommandGuideTurnPayload{
			Recipient:        recipient,
			ExpectedRevision: current.Revision,
			Message:          protocol.ConversationInput{Text: "Guidance while target stops"},
		}, now); err != nil {
			return err
		}
		pending, err := PendingGuidance(ctx, db, recipient)
		if err != nil || !pending {
			return fmt.Errorf("PendingGuidance(running) = (%v, %v), want (true, nil)", pending, err)
		}
		target, err := ReadAgentRun(ctx, db, recipient)
		if err != nil {
			return err
		}
		target.Status = protocol.ConversationStatusStopping
		if err := putAgentRun(ctx, db, target); err != nil {
			return err
		}
		pending, err = PendingGuidance(ctx, db, recipient)
		if err != nil || pending {
			return fmt.Errorf("PendingGuidance(stopping) = (%v, %v), want (false, nil)", pending, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
