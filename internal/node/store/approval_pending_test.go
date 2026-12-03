package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestPendingSessionApprovals(t *testing.T) {
	storage, _, session, turn, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	calls := []canonical.ToolRequest{
		{ID: "first", Name: "first_tool", Arguments: json.RawMessage(`{"value":1}`)},
		{ID: "second", Name: "second_tool", Arguments: json.RawMessage(`{"value":2}`)},
	}
	var approvals []protocol.ApprovalID
	err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		for _, call := range calls {
			record := canonical.NewRecord(turn, "message", ptr(canonical.NewMessage(canonical.Assistant,
				canonical.Block{Index: 0, Kind: "tool_request", Data: &call})), now)
			record.Provenance.Author = "sailry"
			if _, _, err := AppendCanonical(ctx, db, session.ID, record); err != nil {
				return err
			}
			value, _, err := BeginApproval(ctx, db, turn, canonical.ToolIdentity{ID: &call.ID, Name: call.Name, Arguments: call.Arguments}, nil, now)
			if err != nil {
				return err
			}
			approvals = append(approvals, value.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(from int) {
		t.Helper()
		var rows []PendingSessionApprovalRow
		err := storage.Node.Read(ctx, func(db *sql.Conn) error {
			var err error
			rows, err = ListPendingSessionApprovals(ctx, db, session.ID)
			return err
		})
		if err != nil || len(rows) != len(calls)-from {
			t.Fatalf("pending approvals = %+v, %v; want %d", rows, err, len(calls)-from)
		}
		for i, row := range rows {
			call := calls[from+i]
			if row.Approval.ID != approvals[from+i] || row.Approval.Session != session.ID || row.Tool != call.Name ||
				string(row.Arguments) != string(call.Arguments) {
				t.Fatalf("pending approval %d = %+v, want %s %s", i, row, call.Name, call.Arguments)
			}
		}
	}
	check(0)
	err = storage.Node.Write(ctx, func(db *sql.Conn) error {
		input := protocol.CommandResolveApprovalPayload{
			Session: session.ID, Approval: approvals[0], Decision: protocol.ConversationDecision{Kind: "deny"},
		}
		for _, wantEvents := range []bool{true, false} {
			value, events, err := ResolveApproval(ctx, db, input)
			if err != nil {
				return err
			}
			if value.ID != approvals[0] || value.State != protocol.ConversationApprovalStateDenied || (len(events) != 0) != wantEvents {
				return fmt.Errorf("deny = %+v, %d events; want denied approval with events=%t", value, len(events), wantEvents)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check(1)
}
