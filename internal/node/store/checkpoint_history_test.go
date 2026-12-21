package store

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestCheckpointHistoryEmptyPages(t *testing.T) {
	t.Parallel()
	storage, node, session, turn, now := agentHistoryFixture(t, protocol.WorkModeCode)
	id := session.ID
	ctx := t.Context()
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		for range 3 {
			if _, _, err := FinishTurn(ctx, db, turn, protocol.ConversationStatusCompleted, nil, now); err != nil {
				return err
			}
			var err error
			turn, err = delegationFixtureParent(ctx, db, node, session, now)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := storage.Node.Read(ctx, func(db *sql.Conn) error {
		if _, err := readCheckpointHistory(ctx, db, id, nil, 0); err == nil {
			return fmt.Errorf("accepted zero limit")
		}
		if _, err := readCheckpointHistory(ctx, db, protocol.NewSessionID(), nil, 1); err == nil {
			return fmt.Errorf("accepted unknown session")
		}
		turn := protocol.NewTurnID()
		if _, err := readCheckpointHistory(ctx, db, id, &turn, 1); err == nil {
			return fmt.Errorf("accepted foreign cursor")
		}
		var before *protocol.TurnID
		for i := range 2 {
			runs, next, err := historyRuns(ctx, db, id, before, 2)
			if err != nil {
				return err
			}
			h, err := readCheckpointHistory(ctx, db, id, before, 2)
			if err != nil {
				return err
			}
			p := h.Page
			revision, err := historyRevision(ctx, db, id)
			if err != nil {
				return err
			}
			if len(runs) != 2 || p.Session != id || p.Revision != revision || len(p.Entries) != 0 {
				return fmt.Errorf("invalid page %d: %+v", i, p)
			}
			if i == 0 && (next == nil || p.NextBefore == nil || *next != *p.NextBefore || len(p.Runs) != 1 || p.Runs[0].Turn != *next || p.Runs[0].Sequence != runs[0].Sequence) {
				return fmt.Errorf("lost page boundary: %+v", p)
			}
			if i == 1 && (p.NextBefore != nil || len(p.Runs) != 0) {
				return fmt.Errorf("unexpected last page: %+v", p)
			}
			before = p.NextBefore
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
