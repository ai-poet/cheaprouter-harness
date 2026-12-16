// Package moduleapi defines the compile-time contract between Node and
// optional native feature modules.
package moduleapi

import (
	"context"
	"net/http"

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
	// ProviderTransport optionally wraps the transport for an installed
	// model package's authorization, named account requests and model calls.
	// Only inference has a turn ID. Check both package and digest before
	// granting access, then restrict signing to the intended HTTPS routes.
	// Returning nil keeps the original transport.
	ProviderTransport func(name, digest, turnID string, base http.RoundTripper) http.RoundTripper
	Modules           []Module
}
