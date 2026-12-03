package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/prompt"
	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
)

type nativeToolConfig struct {
	moduleID     string
	prepareArgs  func(context.Context, json.RawMessage) (json.RawMessage, error)
	formatResult func(context.Context, json.RawMessage, engine.ToolResult) engine.ToolResult
}

func moduleOperation(spec moduleapi.ToolSpec) operations.Declaration {
	// Operation policy, not the module's presentation declaration, determines
	// whether the shared executor needs approval and may run concurrently.
	readOnly, concurrent := operations.Policy(spec.Operation)
	parameters := spec.Parameters
	if len(parameters) == 0 {
		parameters = operations.Parameters(spec.Operation)
	}
	return operations.Declaration{Spec: operations.Spec{Operation: spec.Operation, Description: spec.Description,
		Parameters: parameters, ReadOnly: readOnly, Concurrent: concurrent}, Name: spec.Name, Initial: spec.Initial}
}

func finishModuleOperation(tool engine.Tool, err error, spec moduleapi.ToolSpec, instruction string, section prompt.Part) (engine.Tool, error) {
	if err != nil {
		return engine.Tool{}, err
	}
	tool.Instruction, tool.TurnSection = strings.TrimSpace(instruction), section
	tool.Display, tool.SearchLabels = spec.Display, spec.SearchLabels()
	return tool, nil
}

func moduleToolContext(ctx context.Context, inv *store.AgentInvocation) context.Context {
	ctx = store.WithCapturedUser(store.WithUser(ctx, inv.User), inv.StorageUser)
	return context.WithValue(ctx, capturedDispatchKey{}, true)
}

func (node *Node) moduleTools(ctx context.Context, inv *store.AgentInvocation, claimed map[string]struct{}) ([]engine.Tool, error) {
	if len(node.registeredModules) == 0 {
		return nil, nil
	}
	if claimed == nil {
		claimed = map[string]struct{}{}
	}
	var tools []engine.Tool
	var catalog moduleTurnCatalog
	for i, entry := range node.registeredModules {
		host := nodeModuleHost{node: node, moduleID: entry.id, turnSession: inv.Session.ID, turnCaller: inv.Caller}
		built, err := node.modules.Modules[i].ToolsForTurn(ctx, host, inv)
		if err != nil {
			return nil, closeModuleTools(closeModuleTools(fmt.Errorf("build native module %q tools: %w", entry.id, err), tools), built)
		}
		for index, tool := range built {
			name := tool.Definition.Name
			if _, duplicate := claimed[name]; duplicate {
				if err := closeModuleTools(nil, built[index:index+1]); err != nil {
					return nil, closeModuleTools(closeModuleTools(err, tools), built[index+1:])
				}
				continue
			}
			claimed[name] = struct{}{}
			catalog.add(&tool, entry.catalog)
			tools = append(tools, tool)
		}
	}
	inv.ModuleToolPresentation = catalog.presentation
	return tools, nil
}

func closeModuleTools(err error, tools []engine.Tool) error {
	for _, tool := range tools {
		if tool.Close != nil {
			err = errors.Join(err, tool.Close())
		}
	}
	return err
}
