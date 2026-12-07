package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/prompt"
	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/plugins"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type turnModuleFixture struct {
	moduleFixture
	entries []moduleapi.ToolMeta
	build   func(context.Context, moduleapi.Host, *store.AgentInvocation) ([]engine.Tool, error)
}

func (m turnModuleFixture) Catalog() []moduleapi.ToolMeta { return m.entries }

func (m turnModuleFixture) ToolsForTurn(ctx context.Context, host moduleapi.Host, inv *store.AgentInvocation) ([]engine.Tool, error) {
	return m.build(ctx, host, inv)
}

func TestModuleToolsInTurn(t *testing.T) {
	const list, drop, read = "module_list_roles", "module_drop_role", "module_read_note"
	listSpec := moduleapi.ToolSpec{Name: list, Description: "List fixture roles.", Operation: protocol.ToolOperationListRoles}
	dropSpec := moduleapi.ToolSpec{Name: drop, Operation: protocol.ToolOperationRemoveRole, Initial: true, ReadOnly: true}
	readSpec := moduleapi.ToolSpec{Name: read, Operation: protocol.ToolOperationReadFileLines, Initial: true, Contexts: []protocol.PluginConversationResource{protocol.PluginConversationResourceWorkspace}}
	display := &protocol.ToolDisplay{Label: "Roster Index"}
	var configured, prepared, formatted atomic.Int32
	module := turnModuleFixture{moduleFixture: "fixture", entries: []moduleapi.ToolMeta{
		{Name: list, Display: display, Presentation: protocol.ToolPresentationDetails, Grouping: protocol.ToolGroupingStandalone},
	}, build: func(ctx context.Context, host moduleapi.Host, inv *store.AgentInvocation) ([]engine.Tool, error) {
		user, err := host.CurrentUser(ctx)
		if err != nil || user.ID != inv.User.ID {
			return nil, errors.New("module host lost the captured user")
		}
		listTool, err := host.ScopedTool(inv, moduleapi.ScopedToolConfig{Spec: listSpec})
		if err != nil {
			return nil, err
		}
		if !listTool.Deferred || listTool.Approval || !listTool.ReadOnly || listTool.Binding.Module != "fixture" {
			return nil, errors.New("module list policy or binding changed")
		}
		if err := listTool.Prepare(ctx, canonical.ToolRequest{ID: "bad", Arguments: json.RawMessage(`{"unknown":true}`)}); err == nil {
			return nil, errors.New("scoped prepare accepted an unknown parameter")
		}
		dropTool, err := host.ScopedTool(inv, moduleapi.ScopedToolConfig{Spec: dropSpec, Instruction: " Fixture instruction. ",
			TurnInstruction: prompt.Part{Key: "fixture", Text: "Fixture turn section."}})
		if err != nil {
			return nil, err
		}
		if dropTool.Deferred || !dropTool.Approval || dropTool.ReadOnly || dropTool.Instruction != "Fixture instruction." || dropTool.TurnSection.Key != "fixture" {
			return nil, errors.New("module write policy or prompt changed")
		}
		configure := dropTool.ConfigureApproval
		dropTool.ConfigureApproval = func(ctx context.Context, db *sql.Conn, call canonical.ToolRequest, approval protocol.ConversationApproval) (protocol.ConversationApproval, error) {
			configured.Add(1)
			return configure(ctx, db, call, approval)
		}
		tools := []engine.Tool{listTool, dropTool}
		if !readSpec.Available(inv) {
			return tools, nil
		}
		readTool, err := host.WorkspaceTool(inv, moduleapi.WorkspaceToolConfig{Spec: readSpec, PrepareArgs: func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
			prepared.Add(1)
			return json.RawMessage(`{"path":"note.txt"}`), nil
		}, FormatResult: func(_ context.Context, args json.RawMessage, result engine.ToolResult) engine.ToolResult {
			if string(args) == `{"path":"note.txt"}` {
				formatted.Add(1)
			}
			result.Value = map[string]any{"fixture": result.Value}
			return result
		}})
		return append(tools, readTool), err
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	script := &agentToolScript{}
	node, err := StartWithOptions(ctx, filepath.Join(t.TempDir(), "profile"), Options{
		MCP: fixtureMCPOptions(), Assembly: moduleapi.Assembly{Modules: []moduleapi.Module{module}},
		Model: func(context.Context, model.Binding) (fantasy.LanguageModel, error) { return script, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("fixture workspace text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	project := commandFixture(t, node, protocol.Command{Kind: "create_project", Data: protocol.ProjectsDraft{
		Name: "Fixture", Path: root, Source: protocol.ProjectsSource{Kind: "local"}, Appearance: protocol.DefaultProjectsAppearance(),
	}}).Data.(protocol.Project)
	role := protocol.DefaultRoleProfile()
	role.ID, role.Key, role.Name, role.Instructions = protocol.NewRoleID(), "fixture-role", "Module fixture role", "Fixture instructions."
	role = commandFixture(t, node, protocol.Command{Kind: "put_role", Data: protocol.CommandPutRolePayload{Role: role}}).Data.(protocol.RoleProfile)
	dropArgs, err := json.Marshal(map[string]string{"role": role.ID.String(), "expected_revision": strconv.FormatUint(role.Revision, 10)})
	if err != nil {
		t.Fatal(err)
	}
	script.reset(func(step int, _ map[string]string) [][3]string {
		switch step {
		case 1:
			return [][3]string{{"discover", "tool_search", `{"query":"Roster Index","limit":1}`}}
		case 2:
			return [][3]string{{"roles", list, `{}`}, {"read", read, `{"path":"other.txt"}`}}
		case 3:
			return [][3]string{{"drop", drop, string(dropArgs)}}
		default:
			return nil
		}
	})
	config := workspaceTurnConfig(t, node)
	config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionAsk
	session := commandFixture(t, node, protocol.Command{Kind: "create_session", Data: protocol.CommandCreateSessionPayload{Project: &project.ID, Config: &config}}).Data.(protocol.Session)
	subscription, err := node.Subscribe(ctx, node.ID(), protocol.Topic{Kind: "node"})
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	commandFixture(t, node, protocol.Command{Kind: "submit_turn", Data: protocol.CommandSubmitTurnPayload{
		Session: session.ID, ExpectedRevision: session.Revision, Message: protocol.ConversationInput{Text: "Read the workspace and the role catalog."},
	}})
	var turn protocol.TurnID
	approved := false
	for turn == (protocol.TurnID{}) {
		var history protocol.ConversationHistory
		err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
			var err error
			history, err = store.ReadConversation(ctx, db, session.ID, nil, 100)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, approval := range history.Page.Approvals {
			if approval.State == protocol.ConversationApprovalStatePending && !approved {
				roles := commandFixture(t, node, protocol.Command{Kind: "list_roles"}).Data.([]protocol.RoleProfile)
				if approval.Source != protocol.ConversationApprovalSourceUser || configured.Load() != 1 ||
					!slices.ContainsFunc(roles, func(value protocol.RoleProfile) bool { return value.ID == role.ID }) {
					t.Fatal("module write did not wait for the configured approval")
				}
				commandFixture(t, node, protocol.Command{Kind: "resolve_approval", Data: protocol.CommandResolveApprovalPayload{
					Session: session.ID, Approval: approval.ID, Decision: protocol.ConversationDecision{Kind: "approve"},
				}})
				approved = true
			}
		}
		for _, run := range history.Page.Runs {
			switch run.Status {
			case protocol.ConversationStatusCompleted:
				turn = run.Turn
			case protocol.ConversationStatusFailed, protocol.ConversationStatusInterrupted, protocol.ConversationStatusCancelled:
				t.Fatalf("module turn failed: %+v", run)
			}
		}
		if turn == (protocol.TurnID{}) {
			if _, err := subscription.Next(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !approved || configured.Load() != 1 || prepared.Load() != 1 || formatted.Load() != 1 {
		t.Fatalf("approval/prepare/format: %t/%d/%d/%d", approved, configured.Load(), prepared.Load(), formatted.Load())
	}
	script.mu.Lock()
	offered, results := script.offered, script.results
	script.mu.Unlock()
	if len(offered) != 4 || slices.Contains(offered[0], list) || !slices.Contains(offered[0], drop) || !slices.Contains(offered[1], list) {
		t.Fatalf("module tool discovery/initial declarations changed: %v", offered)
	}
	for id, fragments := range map[string][]string{
		"roles": {`"kind":"roles"`, role.Name}, "read": {`"fixture"`, "fixture workspace text"}, "drop": {`"kind":"roles"`},
	} {
		for _, fragment := range fragments {
			if !strings.Contains(results[id], fragment) {
				t.Errorf("%s result %q omits %q", id, results[id], fragment)
			}
		}
	}
	roles := commandFixture(t, node, protocol.Command{Kind: "list_roles"}).Data.([]protocol.RoleProfile)
	if strings.Contains(results["drop"], role.Name) || slices.ContainsFunc(roles, func(value protocol.RoleProfile) bool { return value.ID == role.ID }) {
		t.Fatal("approved module role removal was not dispatched")
	}
	err = node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		state, err := store.LoadAgentState(ctx, db, session.ID)
		if err != nil {
			return err
		}
		for _, record := range state.Records {
			p := record.Metadata.Presentation
			if record.Turn == turn && p != nil && p.Tools[list] == protocol.ToolPresentationDetails &&
				p.Groupings[list] == protocol.ToolGroupingStandalone && p.Displays[list].Label == display.Label {
				return nil
			}
		}
		return errors.New("module catalog presentation was not recorded")
	})
	if err != nil {
		t.Fatal(err)
	}
	host := nodeModuleHost{node: node, moduleID: "fixture", turnSession: session.ID}
	if _, err := host.ListProjectSessions(ctx, project.ID, 1); err == nil {
		t.Fatal("module host accepted a context without a verified actor")
	}
	var user protocol.User
	if err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		var err error
		user, err = store.LocalUser(ctx, db)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sessions, err := host.ListProjectSessions(store.WithUser(ctx, user), project.ID, 1)
	if err != nil || len(sessions) != 1 || sessions[0].Session.ID != session.ID || sessions[0].Reply != "Done" {
		t.Fatalf("module project sessions = %+v, %v", sessions, err)
	}
}

func TestModuleToolsKeepWorkspaceAndPluginCatalog(t *testing.T) {
	ctx := t.Context()
	source := t.TempDir()
	manifest := `{"$schema":"` + plugins.ManifestSchema + `","name":"catalog-fixture","version":"0.1.0","extensions":{"dev.sailry.platform":{"api_version":"v1","actions":["roles.read","files.read"],"tools":[{"name":"fixture_read","operation":"files.read"},{"name":"fixture_list","operation":"roles.list"},{"name":"fixture_hidden","operation":"roles.list","contexts":["workspace"]}]}}}`
	if err := os.WriteFile(filepath.Join(source, "plugin.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	capture := func(node *Node) (*store.AgentInvocation, protocol.PluginReference) {
		t.Helper()
		session := sessionFixture(t, node)
		info, err := node.plugins.manager.Install(ctx, source, "", "catalog-fixture")
		if err != nil || info.Extension == nil || len(info.Issues) != 0 {
			t.Fatalf("plugin fixture: %v %v", info.Issues, err)
		}
		owner := plugins.PackageReference(recordTrustPackage(t, node, ctx, info, 0))
		inv := &store.AgentInvocation{Session: session, Turn: protocol.DefaultQueuedTurn(), Run: protocol.DefaultConversationRun()}
		inv.Turn.Config, inv.Turn.Plugins = session.Config, []protocol.PluginReference{owner}
		inv.Run.Turn, inv.Run.Session, inv.Run.Worktree = protocol.NewTurnID(), session.ID, session.Worktree
		if err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
			worktrees, err := store.ReadWorktrees(ctx, db)
			if err != nil {
				return err
			}
			for _, worktree := range worktrees {
				if worktree.ID == session.Worktree {
					inv.Worktree = worktree
					return nil
				}
			}
			return errors.New("fixture worktree is not visible")
		}); err != nil {
			t.Fatal(err)
		}
		return inv, owner
	}
	node := nodeFixture(t)
	inv, owner := capture(node)
	if tools, err := node.moduleTools(ctx, inv, nil); tools != nil || err != nil || inv.ModuleToolPresentation != nil {
		t.Fatalf("empty assembly = %v, %v", tools, err)
	}
	baseline, err := node.workspaceTools(ctx, inv)
	if err != nil {
		t.Fatal(err)
	}
	names := func(tools []engine.Tool) []string {
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Definition.Name)
		}
		return names
	}
	alias := operations.Alias(owner.Name, "fixture_read")
	listAlias := operations.Alias(owner.Name, "fixture_list")
	var owned []string
	for _, tool := range baseline {
		if tool.Binding != nil && tool.Binding.Owner == owner {
			owned = append(owned, tool.Definition.Name)
		}
	}
	if !slices.Equal(owned, []string{alias, listAlias}) {
		t.Fatalf("workspace/scoped package catalog = %v", owned)
	}
	var closed []string
	makeModule := func(id moduleFixture, contributed ...string) turnModuleFixture {
		return turnModuleFixture{moduleFixture: id, build: func(context.Context, moduleapi.Host, *store.AgentInvocation) ([]engine.Tool, error) {
			var tools []engine.Tool
			for _, name := range contributed {
				tools = append(tools, engine.Tool{Definition: fantasy.FunctionTool{Name: name}, Close: func() error {
					closed = append(closed, string(id)+":"+name)
					return nil
				}})
			}
			return tools, nil
		}}
	}
	withModules, err := startModuleFixture(t, filepath.Join(t.TempDir(), "profile"),
		makeModule("first", alias, "fixture_read", "fixture_hidden", "fixture_module"), makeModule("second", "fixture_module"))
	if err != nil {
		t.Fatal(err)
	}
	withInv, _ := capture(withModules)
	got, err := withModules.workspaceTools(ctx, withInv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeModuleTools(nil, got) })
	if want := append(names(baseline), "fixture_module"); !slices.Equal(names(got), want) {
		t.Fatalf("tool list changed: got %v, want %v", names(got), want)
	}
	if !slices.Equal(closed, []string{"first:" + alias, "first:fixture_read", "first:fixture_hidden", "second:fixture_module"}) {
		t.Fatalf("discarded tools not closed exactly once: %v", closed)
	}
	if _, exists := withInv.ModuleToolPresentation.Tools[alias]; exists {
		t.Fatal("a discarded module tool overrode package presentation")
	}
}

func TestModuleToolsClosePartialAssembly(t *testing.T) {
	buildErr, closeErr := errors.New("fixture build failed"), errors.New("fixture close failed")
	var closed []string
	makeModule := func(id moduleFixture, failure error) turnModuleFixture {
		return turnModuleFixture{moduleFixture: id, build: func(_ context.Context, _ moduleapi.Host, _ *store.AgentInvocation) ([]engine.Tool, error) {
			if id == "unreached" {
				t.Fatal("assembly continued after a module failed")
			}
			return []engine.Tool{{Definition: fantasy.FunctionTool{Name: string(id)}, Close: func() error {
				closed = append(closed, string(id))
				if id == "first" {
					return closeErr
				}
				return nil
			}}}, failure
		}}
	}
	modules := []moduleapi.Module{makeModule("first", nil), makeModule("second", nil), makeModule("partial", buildErr), makeModule("unreached", nil)}
	registered, err := registerModules(modules)
	if err != nil {
		t.Fatal(err)
	}
	node := &Node{modules: moduleapi.Assembly{Modules: modules}, registeredModules: registered}
	inv := &store.AgentInvocation{}
	got, err := node.moduleTools(t.Context(), inv, nil)
	if got != nil || !errors.Is(err, buildErr) || !errors.Is(err, closeErr) || !strings.Contains(err.Error(), "partial") {
		t.Fatalf("partial assembly = %v, %v", got, err)
	}
	if !slices.Equal(closed, []string{"first", "second", "partial"}) || inv.ModuleToolPresentation != nil {
		t.Fatalf("partial assembly retained resources or metadata: %v", closed)
	}
}
