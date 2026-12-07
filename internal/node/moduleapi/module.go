// Package moduleapi defines the compile-time contract between Node and
// optional native feature modules.
package moduleapi

import (
	"context"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
)

// Module is a compile-time native Node feature.
type Module interface {
	ID() string
	// ReplacesPlugins declares predecessor packages. Node does not act on this declaration.
	ReplacesPlugins() []string
	Catalog() []ToolMeta
	ToolsForTurn(ctx context.Context, host Host, inv *store.AgentInvocation) ([]engine.Tool, error)
}

// Assembly selects the native modules for a Node. An empty list adds no modules.
type Assembly struct {
	Modules []Module
}
