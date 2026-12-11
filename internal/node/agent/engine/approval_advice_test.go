package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func smartPrecheckFixture(t *testing.T, review script) (*engineFixture, *atomic.Int32) {
	t.Helper()
	var ran atomic.Int32
	tool := objectTool("command", false, false, func(context.Context, canonical.ToolRequest) ToolResult {
		ran.Add(1)
		return ToolResult{Value: "ran"}
	})
	op := protocol.ToolOperationRunCommand
	tool.Binding = &store.ApprovalBinding{Tool: "command", Operation: &op}
	tool.NativeQueue, tool.Approval = true, true
	tool.ConfigureApproval = func(_ context.Context, _ *sql.Conn, _ canonical.ToolRequest, a protocol.ConversationApproval) (protocol.ConversationApproval, error) {
		access := protocol.ProcessAccessUnrestricted
		a.Access = &access
		return a, nil
	}
	m := &scriptedModel{scripts: []script{
		response(call("command", "command", `{"command":"git status"}`), finish()),
		review,
		response(text("Settled"), finish()),
	}}
	f := newFixture(t, m, tool)
	f.r.approvalAdvice = &approvalAdviser{changed: make(chan struct{}), pending: make(map[approvalReviewKey]*approvalReview)}
	f.start()
	return f, &ran
}

func TestSmartPrecheckAdviceNeverDecides(t *testing.T) {
	for _, row := range []struct{ advice, human string }{{"approve", "deny"}, {"deny", "approve"}} {
		t.Run(row.advice, func(t *testing.T) {
			f, ran := smartPrecheckFixture(t, func(ctx context.Context, req fantasy.Call, yield func(fantasy.StreamPart) bool) {
				raw, _ := json.Marshal(req.Prompt)
				if len(req.Tools) != 0 || !strings.Contains(string(raw), "git status") || strings.Contains(string(raw), "private history") {
					t.Error("precheck received tools, conversation history or no command")
				}
				response(text(`{"decision":"`+row.advice+`","reason":"Fixture advice"}`), finish())(ctx, req, yield)
			})
			changed := f.r.ApprovalAdviceChanged()
			turn := f.submit("private history")
			a := f.waitingApproval()
			select {
			case <-changed:
			case <-f.ctx.Done():
				t.Fatal("no advice")
			}
			decision, reason := f.r.ApprovalAdvice(a.Session, a.Turn, a.ID)
			if decision != row.advice || reason != "Fixture advice" || ran.Load() != 0 || f.waitingApproval().State != protocol.ConversationApprovalStatePending {
				t.Fatalf("advice = %q %q, execution count %d", decision, reason, ran.Load())
			}
			if advice, _ := f.r.ApprovalAdvice(protocol.NewSessionID(), a.Turn, a.ID); advice != "" {
				t.Fatal("advice leaked to another session")
			}
			f.command("resolve_approval", &protocol.CommandResolveApprovalPayload{
				Session: a.Session, Approval: a.ID, Decision: protocol.ConversationDecision{Kind: row.human},
			})
			f.waitRun(turn, protocol.ConversationStatusCompleted)
			var want int32
			if row.human == "approve" {
				want = 1
			}
			if got, _ := f.r.ApprovalAdvice(a.Session, a.Turn, a.ID); got != "" || ran.Load() != want {
				t.Fatalf("settled advice = %q, execution count %d (want %d)", got, ran.Load(), want)
			}
		})
	}
}

func TestSmartPrecheckDiscardedAfterHumanStopOrProviderLoss(t *testing.T) {
	for _, scenario := range []string{"human", "stop", "provider loss"} {
		t.Run(scenario, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			f, ran := smartPrecheckFixture(t, func(ctx context.Context, req fantasy.Call, yield func(fantasy.StreamPart) bool) {
				close(started)
				if scenario == "provider loss" {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: context.DeadlineExceeded})
					return
				}
				<-release
				// A slow transport can finish after cancellation.
				response(text(`{"decision":"approve","reason":"Too late"}`), finish())(ctx, req, yield)
			})
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			turn := f.submit("Run the command")
			a := f.waitingApproval()
			select {
			case <-started:
			case <-f.ctx.Done():
				t.Fatal("no precheck request")
			}
			if scenario == "stop" {
				f.command("stop_turn", &protocol.CommandStopTurnPayload{Turn: turn})
				f.waitRun(turn, protocol.ConversationStatusCancelled)
			} else {
				f.command("resolve_approval", &protocol.CommandResolveApprovalPayload{
					Session: a.Session, Approval: a.ID, Decision: protocol.ConversationDecision{Kind: "deny"},
				})
				f.waitRun(turn, protocol.ConversationStatusCompleted)
			}
			close(release)
			f.r.Stop() // Joins an outstanding reviewer as well as the turn.
			if advice, _ := f.r.ApprovalAdvice(a.Session, a.Turn, a.ID); advice != "" || ran.Load() != 0 {
				t.Fatalf("advice = %q, execution count %d", advice, ran.Load())
			}
		})
	}
}

func TestSmartPrecheckRejectsUnreviewableData(t *testing.T) {
	for _, input := range []string{
		`{"command":"git status","description":"token"}`, `{"command":"git status","cwd":"/private"}`,
		`{"command":"git status","command":"git status"}`, `{"command":"git status","access":["workspace"]}`,
		`{"command":"git status","background":true}`, `{"command":"git status"} {}`,
		`{"command":"git status; echo $TOKEN"}`, `{"command":"git status"}` + strings.Repeat(" ", approvalAdviceBytes),
	} {
		if got := reviewableCommand(json.RawMessage(input)); got != "" {
			t.Errorf("accepted unreviewable data: %s", got)
		}
	}
	for _, output := range []string{
		`{"decision":"abstain","reason":"Not enough context"}`,
		`{"decision":"approve","reason":" "}`, `{"decision":"approve","reason":"Control\u202e"}`,
		`{"decision":"approve","reason":"Fine","execute":true}`,
		`{"decision":"deny","decision":"approve","reason":"Ambiguous"}`,
		"```json\n{\"decision\":\"approve\",\"reason\":\"Fine\"}\n```",
	} {
		if _, ok := parseApprovalReview(output); ok {
			t.Errorf("accepted invalid output: %s", output)
		}
	}
}
