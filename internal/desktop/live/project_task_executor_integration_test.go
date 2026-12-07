package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"lukechampine.com/blake3"
)

type projectTaskWriteModel struct {
	fantasy.LanguageModel
	writeTool string
	args      string
	attempt   atomic.Bool
	step      atomic.Int32
	refused   atomic.Bool
}

func (m *projectTaskWriteModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	part := fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "answer", Delta: "Finished"}
	if m.attempt.Load() {
		switch m.step.Add(1) {
		case 1:
			part = fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: "discover", ToolCallName: "tool_search", ToolCallInput: `{"query":"select:` + m.writeTool + `"}`}
		case 2:
			part = fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: "write", ToolCallName: m.writeTool, ToolCallInput: m.args}
		case 3:
			for _, message := range call.Prompt {
				for _, content := range message.Content {
					if result, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](content); ok && result.ToolCallID == "write" {
						if body, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](result.Output); ok {
							m.refused.Store(strings.Contains(strings.ToLower(body.Text), "denied"))
						}
					}
				}
			}
		default:
			return nil, errors.New("unexpected extra project-task model step")
		}
	}
	return func(yield func(fantasy.StreamPart) bool) {
		if yield(part) {
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
		}
	}, nil
}

func TestProjectTaskExecutorCannotWriteWithoutApproval(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	catalog, err := operations.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	script := &projectTaskWriteModel{}
	for _, tool := range catalog.Tools {
		if tool.Operation == protocol.ToolOperationWriteFile && tool.Available(true) {
			script.writeTool = tool.Name
			break
		}
	}
	if script.writeTool == "" {
		t.Fatal("workspace write declaration is missing")
	}
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	const original = "original\n"
	if err = os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(map[string]any{"path": "note.txt", "text": "modified\n", "expected_revision": fmt.Sprintf("%x", blake3.Sum256([]byte(original)))})
	if err != nil {
		t.Fatal(err)
	}
	script.args = string(args)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("scripted model fixture contacted the provider")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer endpoint.Close()
	node, err := node.StartWithOptions(ctx, filepath.Join(t.TempDir(), "profile"), node.Options{
		Model: func(context.Context, model.Binding) (fantasy.LanguageModel, error) { return script, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Stop(context.Background())
	controller := client.New(link.NewLocal(node.ID(), node.ID(), node))
	defer controller.Close()
	do := func(kind string, data any) protocol.Output {
		t.Helper()
		out, err := controller.Do(ctx, protocol.Command{Kind: kind, Data: data})
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		return out
	}
	provider := protocol.DefaultConversationProvider()
	provider.ID, provider.Name, provider.Enabled = protocol.NewProviderID(), "Project test", true
	provider.Endpoint, provider.Api, provider.Authentication = endpoint.URL+"/v1", protocol.ConversationModelApiChatCompletions, protocol.AuthenticationApiKey
	selected := protocol.DefaultConversationModel()
	selected.ID, selected.Context, selected.Output, selected.Tools = "bot-model", 32000, 8000, true
	alternate := selected
	alternate.ID = "team-model"
	provider.DefaultModel, provider.Models = selected.ID, []protocol.ConversationModel{selected, alternate}
	secret := protocol.NewSecret("fixture-key")
	do("save_provider", protocol.CommandSaveProviderPayload{Provider: provider, Secret: &secret})
	bot := protocol.DefaultRoleProfile()
	bot.ID, bot.Key, bot.Name = protocol.NewRoleID(), "project-worker", "Project worker"
	bot.Model = &protocol.RoleModel{Provider: provider.ID, Model: selected.ID}
	bot, _ = detail[protocol.RoleProfile](do("put_role", protocol.CommandPutRolePayload{Role: bot}).Data)
	role := &protocol.RoleReference{ID: bot.ID, Revision: bot.Revision}
	team := protocol.DefaultTeamProfile()
	team.ID, team.Key, team.Name = protocol.NewTeamID(), "project-team", "Project team"
	team.Members = []protocol.RoleID{bot.ID}
	team.MemberModels = map[protocol.RoleID]protocol.RoleModel{bot.ID: {Provider: provider.ID, Model: alternate.ID}}
	team, _ = detail[protocol.TeamProfile](do("put_team", protocol.CommandPutTeamPayload{Team: team}).Data)
	project, _ := detail[protocol.Project](do("register_project", protocol.CommandRegisterProjectPayload{Name: "Task project", Path: root}).Data)
	create := func(title string) protocol.ProjectTaskWork {
		t.Helper()
		card, ok := detail[protocol.ProjectTaskWork](do("create_project_todo", protocol.CreateProjectTodoInput{Project: project.ID, Title: title}).Data)
		if !ok || card.State != protocol.ProjectTaskWorkTodo || card.BoardItem == 0 {
			t.Fatalf("created task = %+v", card)
		}
		return card
	}
	dispatch := func(card protocol.ProjectTaskWork, mode protocol.WorkMode, perm protocol.Permission, recipient *protocol.RoleReference, group *protocol.TeamSelection) protocol.ProjectTaskWork {
		t.Helper()
		work, ok := detail[protocol.ProjectTaskWork](do("start_project_task", protocol.StartProjectTaskInput{
			Project: project.ID, Item: &card.BoardItem, Revision: &card.Revision, Role: recipient, Team: group, Mode: string(mode), Permission: &perm,
		}).Data)
		if !ok || work.State != protocol.ProjectTaskWorkInProgress || work.Session == nil || work.Turn == nil || work.Permission != perm {
			t.Fatalf("dispatched task = %+v", work)
		}
		return work
	}
	wait := func(predicate func() bool) {
		t.Helper()
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for !predicate() {
			select {
			case <-ctx.Done():
				t.Fatal("timed out waiting for project work")
			case <-ticker.C:
			}
		}
	}
	done := func(work protocol.ProjectTaskWork) {
		t.Helper()
		wait(func() bool {
			board, ok := detail[protocol.ProjectTaskBoardView](do("list_project_task_work", protocol.ReadProjectTaskInput{Project: &project.ID}).Data)
			if !ok {
				t.Fatal("missing task board")
			}
			for _, card := range board.Items {
				if card.ID == work.ID {
					if card.State == protocol.ProjectTaskWorkFailed {
						history, err := controller.ReadConversation(ctx, *work.Session, nil)
						for _, run := range history.Page.Runs {
							if run.Turn == *work.Turn {
								t.Fatalf("task failed: %v (%s)", run.Error, run.Status)
							}
						}
						t.Fatalf("task failed: %+v (history read: %v)", card, err)
					}
					return card.State == protocol.ProjectTaskWorkSubmitted
				}
			}
			t.Fatal("task disappeared from board")
			return false
		})
	}
	first := dispatch(create("Warm up"), protocol.WorkModeFlagship, protocol.PermissionFull, role, nil)
	if first.Mode != protocol.WorkModeFlagship {
		t.Fatalf("lost work mode: %v", first.Mode)
	}
	done(first)
	session, _ := detail[protocol.Session](do("read_session", protocol.CommandReadSessionPayload{Session: *first.Session}).Data)
	if session.Config.Permission != protocol.PermissionAsk {
		t.Fatalf("task grant leaked into the conversation: %+v", session.Config)
	}
	session.Config.Permission = protocol.PermissionFull
	do("set_session_config", protocol.CommandSetSessionConfigPayload{
		Session: session.ID, ExpectedRevision: session.Revision, Config: session.Config,
	})
	script.attempt.Store(true)
	work := dispatch(create("Try writing note.txt"), protocol.WorkModePlan, protocol.PermissionAsk, role, nil)
	if work.Mode != protocol.WorkModeCode || *first.Session != *work.Session {
		t.Fatalf("expected Code in the reused Full session: %+v / %+v", first, work)
	}
	capture, _ := detail[protocol.QueuedTurn](do("read_turn_capture", protocol.CommandReadTurnCapturePayload{Session: *work.Session, Turn: *work.Turn}).Data)
	if capture.Config.Permission != protocol.PermissionAsk || capture.Config.Mode != protocol.WorkModeCode || capture.Config.Model != selected.ID {
		t.Fatalf("wrong Bot execution capture: %+v", capture.Config)
	}
	session, _ = detail[protocol.Session](do("read_session", protocol.CommandReadSessionPayload{Session: *work.Session}).Data)
	if session.Config.Permission != protocol.PermissionFull || session.Config.Mode != protocol.WorkModeFlagship {
		t.Fatalf("task settings rewrote the reused conversation: %+v", session.Config)
	}
	unchanged := func() {
		t.Helper()
		body, err := os.ReadFile(path)
		if err != nil || string(body) != original {
			t.Fatalf("unapproved write changed the file: %q, %v", body, err)
		}
	}
	wait(func() bool {
		history, err := controller.ReadConversation(ctx, *work.Session, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, approval := range history.Page.Approvals {
			if approval.State == protocol.ConversationApprovalStatePending {
				unchanged()
				do("resolve_approval", protocol.CommandResolveApprovalPayload{Session: *work.Session, Approval: approval.ID, Decision: protocol.ConversationDecision{Kind: "deny"}})
				return true
			}
		}
		for _, run := range history.Page.Runs {
			if run.Turn == *work.Turn && run.FinishedMs != nil {
				t.Fatalf("write did not require approval: %+v", run)
			}
		}
		return false
	})
	done(work)
	unchanged()
	if !script.refused.Load() {
		t.Fatal("the model did not receive the refused write result")
	}
	script.attempt.Store(false)
	group := dispatch(create("Send to Team"), protocol.WorkModeCode, protocol.PermissionProject, nil, &protocol.TeamSelection{ID: team.ID, Revision: &team.Revision})
	capture, _ = detail[protocol.QueuedTurn](do("read_turn_capture", protocol.CommandReadTurnCapturePayload{Session: *group.Session, Turn: *group.Turn}).Data)
	if *group.Session == *work.Session || capture.Config.Model != alternate.ID || capture.Config.Permission != protocol.PermissionProject {
		t.Fatalf("wrong Team execution capture: %+v", capture)
	}
	done(group)
}
