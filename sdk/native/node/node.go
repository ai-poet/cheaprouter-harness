// Package node exposes the native Node assembly and module contracts.
package node

import (
	"context"

	"github.com/ai-poet/cheaprouter-harness/internal/node"
)

type Node = node.Node
type Options = node.Options

func StartWithOptions(ctx context.Context, path string, options Options) (*Node, error) {
	return node.StartWithOptions(ctx, path, options)
}
