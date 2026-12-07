package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const handoffFixtureTool = "check_fixture"

func TestChildTurnLimitHandoff(t *testing.T) {
	t.Parallel()
	const tool = handoffFixtureTool
	const finding = "The parser is checked; the writer remains unverified."
	longAnswer := finding + strings.Repeat("界", 1600)
	for _, tc := range []struct {
		name       string
		limit      uint32
		steps      int
		partial    bool
		background bool
		answer     string
	}{
		{"default budget continues beyond 20", 0, 22, false, false, finding},
		{"early completion", 4, 1, false, false, finding},
		{"foreground handoff", 3, 2, true, false, longAnswer},
		{"background handoff on only step", 1, 0, true, true, longAnswer},
		{"unsolicited calls without text", 2, 1, true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			language := &scriptedModel{}
			var calls, wantCalls []string
			for i := range tc.steps {
				id := fmt.Sprintf("work-%d", i)
				language.scripts = append(language.scripts, response(call(id, tool, `{}`), finish()))
				wantCalls = append(wantCalls, id)
			}
			var final []fantasy.StreamPart
			if tc.partial {
				final = append(final,
					fantasy.StreamPart{Type: fantasy.StreamPartTypeToolInputStart, ID: "forbidden", ToolCallName: tool},
					fantasy.StreamPart{Type: fantasy.StreamPartTypeToolInputDelta, ID: "forbidden", Delta: "{}"},
					fantasy.StreamPart{Type: fantasy.StreamPartTypeToolInputEnd, ID: "forbidden"},
					call("forbidden", tool, `{}`))
			}
			if tc.answer != "" {
				final = append(final, text(tc.answer))
			}
			language.scripts = append(language.scripts, response(append(final, finish())...))
			f, parent := delegationFixture(t, language)
			f.r.tools = []Tool{objectTool(tool, true, false, func(_ context.Context, c canonical.ToolRequest) ToolResult {
				calls = append(calls, c.ID)
				return ToolResult{Value: c.ID}
			})}
			session, turn := spawnBudgetChild(t, f, parent, tc.limit, tc.background)
			f.start()
			var delivered bool
			var err error
			if tc.background {
				f.waitRun(turn, protocol.ConversationStatusCompleted)
				delivered, err = f.r.deliverBackground(parent, false)
			} else {
				delivered, err = f.r.foregroundStep(parent)
			}
			if !delivered || err != nil {
				t.Fatalf("child result not delivered: %t, %v", delivered, err)
			}
			f.r.workers.Wait()
			if !slices.Equal(calls, wantCalls) || language.count() != tc.steps+1 {
				t.Fatalf("executed %v, want %v; model called %d times, want %d", calls, wantCalls, language.count(), tc.steps+1)
			}
			for _, request := range language.calls[:tc.steps] {
				if !slices.Contains(offeredNames(request), tool) {
					t.Fatal("ordinary work step did not offer tools")
				}
			}
			finalRequest := language.calls[tc.steps]
			result := mustHaveCallback(t, f.state().Records, session, turn, protocol.ConversationBackgroundOutcomeCompleted)
			if tc.partial {
				if len(finalRequest.Tools) != 0 || !strings.Contains(promptText(finalRequest), fmt.Sprintf("%d/%d used. Final step: no tools", tc.steps, tc.limit)) {
					t.Fatal("final request was not a tool-free handoff")
				}
				if tc.steps > 0 && !strings.Contains(promptText(finalRequest), fmt.Sprintf("work-%d", tc.steps-1)) {
					t.Fatal("handoff lost the last tool receipt")
				}
				assertHandoffNotice(t, result, tc.answer)
			} else if !slices.Contains(offeredNames(finalRequest), tool) || result.Notice.Summary != nil || result.Response == nil || *result.Response != tc.answer {
				t.Fatal("early answer did not retain normal tool availability and delivery")
			}
			args, _ := json.Marshal(map[string]any{"session": session, "turn": turn})
			wait := f.r.waitChild(parent, canonical.ToolRequest{ID: "wait", Name: "wait_agent", Arguments: args})
			value, ok := wait.Value.(map[string]any)
			if wait.Failure != nil || !ok || value["turn"] != turn || (value["partial"] == true) != tc.partial ||
				tc.partial && value["turn_limit"] != store.ChildTurnLimitSummary {
				t.Fatalf("wait_agent did not return the expected result: %v", wait)
			}
			full, ok := value["response"].(*string)
			if !ok || tc.answer == "" && full != nil || tc.answer != "" && (full == nil || *full != tc.answer) {
				t.Fatal("wait_agent did not preserve the full response")
			}
			state, err := f.r.load(f.ctx, session)
			if err != nil || len(pending(state.Records)) != 0 {
				t.Fatalf("child state left pending calls or was unreadable: %v", err)
			}
		})
	}
}

func spawnBudgetChild(t *testing.T, f *engineFixture, parent *execution, limit uint32, background bool) (protocol.SessionID, protocol.TurnID) {
	t.Helper()
	role := protocol.RoleProfile{ID: protocol.NewRoleID(), Key: "worker", Name: "Worker"}
	if findTool(f.r.tools, handoffFixtureTool) != nil {
		role.Tools = &[]protocol.PluginConversationTool{{Kind: "builtin", Data: &protocol.PluginConversationToolBuiltinPayload{Name: handoffFixtureTool}}}
	}
	if limit != 0 {
		role.MaxTurns = &limit
	}
	parent.inv.Turn.Roles.Profiles = []protocol.RoleProfile{role}
	roster, err := json.Marshal(parent.inv.Turn.Roles)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Node.Write(f.ctx, func(db *sql.Conn) error {
		_, err := db.ExecContext(f.ctx, "UPDATE turns SET roles=?2 WHERE id=?1", parent.inv.Run.Turn.String(), roster)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.r.captureTools(parent); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"task": "Check the fixture", "role": "worker", "background": background})
	spawn := canonical.ToolRequest{ID: "spawn", Name: "spawn_agent", Arguments: args}
	reply := canonical.NewRecord(parent.inv.Run.Turn, "message", canonical.NewMessage(canonical.Assistant, canonical.Block{Kind: "tool_request", Data: &spawn}), f.r.clock.Now())
	reply.Provenance.Author = "assistant"
	if err := f.r.save(parent.ctx, parent.inv.Session.ID, reply); err != nil {
		t.Fatal(err)
	}
	admitted := f.r.spawnChild(parent, spawn, args)
	if admitted.Failure != nil {
		t.Fatal(admitted.Failure)
	}
	ids := admitted.Value.(map[string]any)
	return ids["session"].(protocol.SessionID), ids["turn"].(protocol.TurnID)
}

func assertHandoffNotice(t *testing.T, result canonical.BackgroundResult, answer string) {
	t.Helper()
	if result.Notice.Summary == nil {
		t.Fatal("missing turn-limit summary")
	}
	summary := *result.Notice.Summary
	if answer == "" {
		if summary != store.ChildTurnLimitSummary || result.Response != nil {
			t.Fatalf("tool-only handoff did not use the fallback: %+v", result)
		}
		return
	}
	prefix, preview, ok := strings.Cut(summary, "\n")
	if !ok || !strings.Contains(prefix, "guide_agent") || !strings.HasPrefix(answer, preview) || !utf8.ValidString(preview) || len(summary) > 512 || len(summary) < 510 {
		t.Fatalf("invalid bounded handoff notice: %q", summary)
	}
	if result.Response == nil || !strings.HasPrefix(*result.Response, preview) {
		t.Fatal("handoff lost its separate response")
	}
}

func TestChildHandoffRollsBackWithTurnLimitNote(t *testing.T) {
	const answer = "This handoff must roll back"
	f, parent := delegationFixture(t, &scriptedModel{scripts: []script{response(text(answer), finish())}})
	if err := f.db.Node.Write(f.ctx, func(db *sql.Conn) error {
		_, err := db.ExecContext(f.ctx, `CREATE TRIGGER refuse_turn_limit BEFORE INSERT ON agent_events
			WHEN json_extract(NEW.body,'$.metadata.runtime.notes.turn_limit')=1
			BEGIN SELECT RAISE(ABORT,'injected turn-limit note failure'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	session, turn := spawnBudgetChild(t, f, parent, 1, true)
	f.start()
	f.waitRun(turn, protocol.ConversationStatusFailed)
	state, err := f.r.load(f.ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(state.Records)
	if err != nil || strings.Contains(string(body), answer) || strings.Contains(string(body), `"turn_limit":true`) {
		t.Fatalf("handoff reply or note survived rejected transaction: %s, %v", body, err)
	}
}
