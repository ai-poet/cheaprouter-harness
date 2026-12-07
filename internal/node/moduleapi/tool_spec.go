package moduleapi

import (
	"context"
	"encoding/json"
	"runtime"
	"slices"
	"strings"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// ToolMeta describes the static presentation of a native module tool.
type ToolMeta struct {
	Name         string                    `json:"name"`
	Presentation protocol.ToolPresentation `json:"presentation,omitempty"`
	Grouping     protocol.ToolGrouping     `json:"grouping,omitempty"`
	Display      *protocol.ToolDisplay     `json:"display,omitempty"`
}

// ToolSpec is the declaration of a native tool, typically embedded as JSON.
type ToolSpec struct {
	Name         string                                `json:"name"`
	Description  string                                `json:"description"`
	Operation    protocol.ToolOperation                `json:"operation,omitempty"`
	Parameters   json.RawMessage                       `json:"parameters"`
	Initial      bool                                  `json:"initial,omitempty"`
	ReadOnly     bool                                  `json:"read_only,omitempty"`
	Concurrent   bool                                  `json:"concurrent,omitempty"`
	Contexts     []protocol.PluginConversationResource `json:"contexts,omitempty"`
	Platforms    []string                              `json:"platforms,omitempty"`
	Presentation protocol.ToolPresentation             `json:"presentation,omitempty"`
	Grouping     protocol.ToolGrouping                 `json:"grouping,omitempty"`
	Display      *protocol.ToolDisplay                 `json:"display,omitempty"`
}

// CatalogSpec pairs module-level instructions with the tool declarations.
type CatalogSpec struct {
	Instructions string     `json:"instructions,omitempty"`
	Tools        []ToolSpec `json:"tools"`
}

// LoadCatalog decodes a tool catalog and fills policy and presentation defaults.
func LoadCatalog(raw []byte) (CatalogSpec, error) {
	var catalog CatalogSpec
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return catalog, err
	}
	for i := range catalog.Tools {
		tool := &catalog.Tools[i]
		if tool.Operation != "" && !tool.ReadOnly && !tool.Concurrent {
			tool.ReadOnly, tool.Concurrent = operations.Policy(tool.Operation)
		}
		meta := tool.Meta()
		tool.Presentation, tool.Grouping = meta.Presentation, meta.Grouping
	}
	return catalog, nil
}

// Available reports whether the captured turn matches the tool's platform and context.
func (s ToolSpec) Available(inv *store.AgentInvocation) bool {
	if len(s.Platforms) > 0 && !slices.Contains(s.Platforms, runtime.GOOS) {
		return false
	}
	config := inv.Turn.Config
	if len(s.Contexts) == 0 {
		// Resource conversations without an assistant offer contextless tools
		// only for session artifacts, as in the workspace tool path.
		return config.Resource == nil || config.Assistant != nil || strings.HasPrefix(string(s.Operation), "artifacts.")
	}
	resource := protocol.PluginConversationResourcePlugin
	if inv.Worktree.Project != nil {
		resource = protocol.PluginConversationResourceWorkspace
	}
	return slices.Contains(s.Contexts, resource)
}

// Meta returns the presentation metadata, with defaults applied.
func (s ToolSpec) Meta() ToolMeta {
	presentation := s.Presentation
	if presentation == "" {
		presentation = protocol.ToolPresentationSummary
	}
	grouping := s.Grouping
	if grouping == "" {
		grouping = protocol.ToolGroupingSequence
	}
	return ToolMeta{Name: s.Name, Presentation: presentation, Grouping: grouping, Display: s.Display}
}

// SearchLabels returns sorted, deduplicated display labels for tool discovery.
func (s ToolSpec) SearchLabels() []string {
	if s.Display == nil {
		return nil
	}
	labels := []string{s.Display.Label}
	for _, label := range s.Display.Locales {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	return slices.Compact(labels)
}

// BuildCustomTool binds a native declaration to a module-owned executor.
func BuildCustomTool(spec ToolSpec, instruction string, execute func(context.Context, canonical.ToolRequest) engine.ToolResult) (engine.Tool, error) {
	var schema map[string]any
	if err := json.Unmarshal(spec.Parameters, &schema); err != nil {
		return engine.Tool{}, err
	}
	return engine.Tool{
		Definition:   fantasy.FunctionTool{Name: spec.Name, Description: spec.Description, InputSchema: schema},
		SchemaJSON:   spec.Parameters,
		ReadOnly:     spec.ReadOnly,
		Concurrent:   spec.Concurrent,
		Deferred:     !spec.Initial,
		Approval:     !spec.ReadOnly,
		Instruction:  strings.TrimSpace(instruction),
		Display:      spec.Display,
		SearchLabels: spec.SearchLabels(),
		Execute:      execute,
	}, nil
}
