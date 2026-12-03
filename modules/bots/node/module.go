// Package botsnode provides native Node tools for the Bot roster.
package botsnode

import (
	"context"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

var listRoles = moduleapi.ToolSpec{
	Name:        "list_roles",
	Description: "List public role definitions and exact revisions in the Bot roster.",
	Operation:   protocol.ToolOperationListRoles,
}

type module struct{}

// Module returns the native Bot roster module.
func Module() moduleapi.Module { return module{} }

func (module) ID() string                    { return "bots" }
func (module) ReplacesPlugins() []string     { return nil }
func (module) Catalog() []moduleapi.ToolMeta { return []moduleapi.ToolMeta{listRoles.Meta()} }

func (module) ToolsForTurn(_ context.Context, host moduleapi.Host, inv *store.AgentInvocation) ([]engine.Tool, error) {
	if !listRoles.Available(inv) {
		return nil, nil
	}
	tool, err := host.ScopedTool(inv, moduleapi.ScopedToolConfig{Spec: listRoles})
	if err != nil {
		return nil, err
	}
	return []engine.Tool{tool}, nil
}
