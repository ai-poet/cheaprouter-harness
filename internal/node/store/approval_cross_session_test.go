package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestCrossSessionApproval(t *testing.T) {
	storage, node, target, turn, now := agentHistoryFixture(t, protocol.WorkModeCode)
	ctx := t.Context()
	err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		current, _, err := createSession(ctx, db, node, storage.Profile, protocol.CommandCreateSessionPayload{Config: &target.Config})
		if err != nil {
			return err
		}
		source := current.Data.(protocol.Session).ID
		run, err := ReadAgentRun(ctx, db, turn)
		if err != nil {
			return err
		}
		bot := protocol.NewRoleID()
		run.Speaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerBot, ID: bot.String(), Name: "Fixture Bot"}
		if err := putAgentRun(ctx, db, run); err != nil {
			return err
		}
		var approvals []protocol.ApprovalID
		for _, id := range []string{"first", "second"} {
			call := canonical.ToolRequest{ID: id, Name: "fixture_tool", Arguments: json.RawMessage(`{}`)}
			record := canonical.NewRecord(turn, "message", ptr(canonical.NewMessage(canonical.Assistant,
				canonical.Block{Index: 0, Kind: "tool_request", Data: &call})), now)
			record.Provenance.Author = "sailry"
			if _, _, err := AppendCanonical(ctx, db, target.ID, record); err != nil {
				return err
			}
			value, _, err := BeginApproval(ctx, db, turn, canonical.ToolIdentity{ID: &call.ID, Name: call.Name, Arguments: call.Arguments}, nil, now)
			if err != nil {
				return err
			}
			approvals = append(approvals, value.ID)
		}
		input := protocol.CommandResolveApprovalPayload{Session: target.ID, FromSession: &source, Approval: approvals[0],
			Decision: protocol.ConversationDecision{Kind: "approve"}}
		execute := func(caller protocol.NodeID, payload protocol.CommandResolveApprovalPayload) (protocol.Output, []protocol.Event, error) {
			request := protocol.NewRequest(node, protocol.Command{Kind: "resolve_approval", Data: &payload})
			return ExecuteAgentCommand(ctx, db, node, storage.Profile, caller, request, now)
		}
		if _, _, err := execute(node, input); !privateBotFault(err, protocol.ErrorCodePermissionDenied) {
			return fmt.Errorf("unverified discussion: %v", err)
		}
		association := protocol.NewBotDiscussion(bot)
		association.Directory = protocol.DirectoryBot
		if err := insertSessionAssociation(ctx, db, target.ID, *association); err != nil {
			return err
		}
		before := ctx
		for _, c := range []struct {
			name   string
			caller protocol.NodeID
			edit   func(*protocol.CommandResolveApprovalPayload)
			code   protocol.ErrorCode
		}{
			{"paired controller", protocol.NodeID{42}, nil, protocol.ErrorCodePermissionDenied},
			{"same session", node, func(p *protocol.CommandResolveApprovalPayload) { p.FromSession = &target.ID }, protocol.ErrorCodePermissionDenied},
			{"different target", node, func(p *protocol.CommandResolveApprovalPayload) { p.Session = source }, protocol.ErrorCodeWrongTarget},
			{"remember", node, func(p *protocol.CommandResolveApprovalPayload) { p.Decision.Kind = "approve_session" }, protocol.ErrorCodeInvalidRequest},
			{"remember prefix", node, func(p *protocol.CommandResolveApprovalPayload) { p.Decision.Kind = "approve_prefix" }, protocol.ErrorCodeInvalidRequest},
			{"different tenant", node, func(*protocol.CommandResolveApprovalPayload) { ctx = WithCapturedUser(ctx, protocol.UserID{42}) }, protocol.ErrorCodePermissionDenied},
		} {
			attempt := input
			if c.edit != nil {
				c.edit(&attempt)
			}
			_, events, err := execute(c.caller, attempt)
			ctx = before
			if !privateBotFault(err, c.code) || len(events) != 0 {
				return fmt.Errorf("%s: %v with %d events", c.name, err, len(events))
			}
		}
		for i, kind := range []string{"approve", "deny"} {
			input.Approval, input.Decision.Kind = approvals[i], kind
			out, events, err := execute(node, input)
			if err != nil {
				return err
			}
			value := out.Data.(protocol.ConversationApproval)
			want := protocol.ConversationApprovalStateApproved
			if kind == "deny" {
				want = protocol.ConversationApprovalStateDenied
			}
			if value.ID != approvals[i] || value.State != want || len(events) == 0 ||
				kind == "approve" && (value.Choice == nil || value.Choice.Kind != "once") ||
				kind == "deny" && value.Choice != nil {
				return fmt.Errorf("%s: %+v with %d events", kind, value, len(events))
			}
		}
		var rules int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM agent_approval_rules").Scan(&rules); err != nil {
			return err
		}
		if rules != 0 {
			return fmt.Errorf("cross-session decisions created %d remembered grants", rules)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
