package node

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type squadDispatchModel struct {
	fantasy.LanguageModel
	answer string
	check  func(fantasy.Call) error
}

func (m squadDispatchModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	if err := m.check(call); err != nil {
		return nil, err
	}
	return func(yield func(fantasy.StreamPart) bool) {
		if yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "answer", Delta: m.answer}) {
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
		}
	}, nil
}

func TestSquadDispatchFreezesMemberModels(t *testing.T) {
	t.Parallel()
	var parent protocol.SessionID
	var parentProvider, memberProvider protocol.ProviderID
	const task = "Summarize the supplied note."
	bind := func(_ context.Context, binding model.Binding) (fantasy.LanguageModel, error) {
		m := squadDispatchModel{answer: "Fixture result from " + binding.Provider.ID.String()}
		m.check = func(call fantasy.Call) error {
			text := fmt.Sprint(call.Prompt)
			if binding.Session == parent {
				if binding.Provider.ID != parentProvider || !strings.Contains(text, "Fixture result from "+memberProvider.String()) ||
					!strings.Contains(text, "Fixture result from "+parentProvider.String()) {
					return fmt.Errorf("parent did not receive both results using its own model")
				}
			} else {
				if !strings.Contains(text, task) || !strings.Contains(text, "note.txt") || strings.Contains(text, "Fixture squad") {
					return fmt.Errorf("child did not receive the task and context without the team recipient")
				}
				if binding.Provider.ID == memberProvider && binding.Config.Mode != protocol.WorkModePlan {
					return fmt.Errorf("team dispatch dropped the member's read-only restriction")
				}
			}
			return nil
		}
		return m, nil
	}
	n, err := StartWithOptions(t.Context(), filepath.Join(t.TempDir(), "profile"), Options{MCP: fixtureMCPOptions(), Model: bind})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Stop(context.Background())
	config, custom := workspaceTurnConfig(t, n), workspaceTurnConfig(t, n)
	config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionAsk
	parentProvider, memberProvider = config.Provider, custom.Provider
	// Dispatch is available even in a model-only parent. The roster is
	// applied to the addressed turn, not to the conversation itself.
	session := commandFixture(t, n, protocol.Command{Kind: "create_session", Data: protocol.CommandCreateSessionPayload{Config: &config}}).Data.(protocol.Session)
	session = commandFixture(t, n, protocol.Command{Kind: "set_session_team", Data: protocol.CommandSetSessionExecutionPayload{
		Session: session.ID, ExpectedRevision: session.Revision, Execution: protocol.ConversationExecutionModel,
	}}).Data.(protocol.Session)
	parent = session.ID
	putMember := func(key string, readOnly bool) protocol.RoleID {
		role := protocol.DefaultRoleProfile()
		role.ID, role.Name, role.Key, role.ReadOnly = protocol.NewRoleID(), key, key, readOnly
		return commandFixture(t, n, protocol.Command{Kind: "put_role", Data: protocol.CommandPutRolePayload{Role: role}}).Data.(protocol.RoleProfile).ID
	}
	first, second := putMember("first", false), putMember("second", true)
	team := protocol.DefaultTeamProfile()
	team.ID, team.Name, team.Key = protocol.NewTeamID(), "Fixture squad", "fixture-squad"
	team.Members, team.Lead = []protocol.RoleID{first, second}, &second
	team.MemberModels = map[protocol.RoleID]protocol.RoleModel{second: {Provider: memberProvider, Model: custom.Model}}
	team = commandFixture(t, n, protocol.Command{Kind: "put_team", Data: protocol.CommandPutTeamPayload{Team: team}}).Data.(protocol.TeamProfile)
	message := func(revision uint64) protocol.ConversationInput {
		return protocol.ConversationInput{Text: task, References: []protocol.ConversationReference{
			{Target: protocol.ConversationReferenceTarget{Kind: "team", Data: protocol.TeamReference{ID: team.ID, Revision: revision}}, Label: team.Name},
			{Target: protocol.ConversationReferenceTarget{Kind: "file", Data: "note.txt"}, Label: "note"},
		}}
	}
	command := func(revision uint64) protocol.Command {
		return protocol.Command{Kind: "queue_turn", Data: protocol.CommandQueueTurnPayload{Session: session.ID, ExpectedRevision: session.Revision, Message: message(revision)}}
	}
	bad := dispatchFixture(t, n, n.ID(), protocol.NewRequest(n.ID(), command(team.Revision+1)))
	if bad.Fault == nil || bad.Fault.Code != protocol.ErrorCodeRevisionConflict {
		t.Fatalf("stale recipient: %+v", bad)
	}
	turn := commandFixture(t, n, command(team.Revision)).Data.(protocol.QueuedTurn)
	if session.Roles.Execution != protocol.ConversationExecutionModel ||
		turn.Roles.Team == nil || turn.Roles.Team.Revision != team.Revision || turn.Roles.Models[second].Provider != memberProvider {
		t.Fatalf("queued roster: %+v", turn.Roles)
	}
	old := team.Revision
	team.Members, team.Lead, team.MemberModels = []protocol.RoleID{first}, nil, nil
	commandFixture(t, n, protocol.Command{Kind: "put_team", Data: protocol.CommandPutTeamPayload{Team: team, ExpectedRevision: old}})
	sub, err := n.Subscribe(t.Context(), n.ID(), protocol.Topic{Kind: "node"})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	commandFixture(t, n, protocol.Command{Kind: "start_queued_turn", Data: protocol.CommandStartQueuedTurnPayload{Turn: turn.ID}})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for {
		var history protocol.ConversationHistory
		var current protocol.Session
		err = n.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
			current, err = store.ReadSession(ctx, db, session.ID)
			if err != nil {
				return err
			}
			history, err = store.ReadConversation(ctx, db, session.ID, nil, 100)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range history.Page.Runs {
			if run.Turn != turn.ID || run.FinishedMs == nil {
				continue
			}
			if run.Status != protocol.ConversationStatusCompleted {
				t.Fatalf("parent %s: %v; children=%+v", run.Status, run.Error, history.Page.Children)
			}
			roles := map[protocol.RoleID]bool{}
			for _, child := range history.Page.Children {
				if child.Origin.Role == nil || child.Origin.Turn != turn.ID || child.Run.Status != protocol.ConversationStatusCompleted {
					t.Fatalf("unexpected child: %+v", child)
				}
				roles[*child.Origin.Role] = true
			}
			if len(history.Page.Children) != 2 || !roles[first] || !roles[second] ||
				current.Revision != session.Revision || current.Roles.Team != nil || current.Config.Provider != parentProvider {
				t.Fatalf("dispatch must use exactly the frozen members without rewriting the session: %+v / %+v", roles, current)
			}
			return
		}
		if _, err = sub.Next(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
