package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// scopedTools binds the declared local model and role catalog operations of a
// turn. Each call is dispatched under the declaring package, so the store
// checks its declared software action, and a model removal is admitted only as
// the approved call that captured it. Handler tools wrap these bindings with
// their script preparation.
func (node *Node) scopedTools(inv *store.AgentInvocation, catalog *operations.Catalog) ([]engine.Tool, error) {
	var tools []engine.Tool
	for _, declaration := range catalog.Tools {
		if !operations.ScopedOperation(declaration.Operation) || !slices.Contains(inv.Turn.Plugins, declaration.Owner) ||
			!availableOperationTool(inv, declaration) ||
			inv.Turn.Config.Resource != nil && inv.Turn.Config.Assistant == nil && len(declaration.Contexts) == 0 {
			continue
		}
		tool, err := node.buildScopedTool(declaration, inv, nativeToolConfig{})
		if err != nil {
			return nil, err
		}
		tools = append(tools, tool)
	}
	return tools, nil
}
func (node *Node) buildScopedTool(declaration operations.Declaration, inv *store.AgentInvocation, cfg nativeToolConfig) (engine.Tool, error) {
	var schema map[string]any
	if err := json.Unmarshal(declaration.Parameters, &schema); err != nil {
		return engine.Tool{}, err
	}
	tool := engine.Tool{Definition: fantasy.FunctionTool{Name: declaration.Name, Description: declaration.Description, InputSchema: schema}, SchemaJSON: declaration.Parameters,
		ReadOnly: declaration.ReadOnly, Concurrent: declaration.Concurrent, Deferred: !declaration.Initial, Approval: !declaration.ReadOnly,
		Binding: &store.ApprovalBinding{Owner: declaration.Owner, Tool: declaration.Name, Operation: &declaration.Operation}}
	scope := protocol.PluginContext{Turn: &inv.Run.Turn, Package: declaration.Owner, Worktree: &inv.Run.Worktree, Session: &inv.Session.ID, Surface: protocol.PluginDesktopSurface{Kind: "workspace"}}
	var mu sync.Mutex
	calls := map[string]*protocol.Request{}
	var approvals map[string]protocol.ApprovalID
	if cfg.moduleID != "" {
		tool.Binding.Module = cfg.moduleID
		approvals = map[string]protocol.ApprovalID{}
		tool.ReleasePrepared = func(call canonical.ToolRequest) {
			mu.Lock()
			delete(calls, call.ID)
			delete(approvals, call.ID)
			mu.Unlock()
		}
	}
	tool.Prepare = func(ctx context.Context, call canonical.ToolRequest) error {
		args := call.Arguments
		if cfg.prepareArgs != nil {
			var err error
			args, err = cfg.prepareArgs(ctx, args)
			if err != nil {
				return err
			}
		}
		command, err := operations.ScopedCommand(declaration.Operation, args, inv.Session.ID)
		if err != nil {
			return err
		}
		// An invalid definition is refused before its approval is requested.
		if save, saving := command.Data.(*protocol.CommandPutRolePayload); saving {
			if err := store.ValidateRole(save.Role); err != nil {
				return err
			}
		}
		request := protocol.NewRequest(node.ID(), command)
		if cfg.moduleID == "" {
			request.Plugin = &scope
		}
		mu.Lock()
		calls[call.ID] = &request
		mu.Unlock()
		return nil
	}
	tool.ConfigureApproval = func(ctx context.Context, db *sql.Conn, call canonical.ToolRequest, value protocol.ConversationApproval) (protocol.ConversationApproval, error) {
		mu.Lock()
		command := calls[call.ID].Command
		mu.Unlock()
		return store.ConfigureWorkspaceApproval(ctx, db, inv.Run.Turn, value, declaration.Operation, command, nil)
	}
	tool.Approved = func(call canonical.ToolRequest, approval protocol.ApprovalID, request protocol.RequestID) {
		mu.Lock()
		defer mu.Unlock()
		calls[call.ID].ID = request
		if approvals != nil {
			approvals[call.ID] = approval
		}
	}
	tool.Execute = func(ctx context.Context, call canonical.ToolRequest) engine.ToolResult {
		mu.Lock()
		request := calls[call.ID]
		delete(calls, call.ID)
		approval := approvals[call.ID]
		delete(approvals, call.ID)
		mu.Unlock()
		if request == nil {
			return workspaceToolFault(errors.New("native tool was not prepared"))
		}
		cancelled, lost := "plugin tool was cancelled", "plugin tool response is unavailable"
		if cfg.moduleID != "" {
			ctx = moduleToolContext(ctx, inv)
			cancelled, lost = "tool was cancelled", "tool response is unavailable"
			if !declaration.ReadOnly {
				if err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
					return store.ApprovedWorkspaceRequest(ctx, db, inv.Run.Turn, approval, *request)
				}); err != nil {
					return workspaceToolFault(err)
				}
			}
		}
		output, err := node.connectionDispatch(ctx, *request, connectionFault(protocol.ErrorCodeCancelled, cancelled),
			connectionFault(protocol.ErrorCodeOutcomeUnknown, lost))
		if err != nil {
			return workspaceToolFault(err)
		}
		value, err := operations.ScopedOutput(declaration.Operation, output)
		if err != nil {
			return workspaceToolFault(err)
		}
		return engine.ToolResult{Value: value}
	}
	return tool, nil
}
