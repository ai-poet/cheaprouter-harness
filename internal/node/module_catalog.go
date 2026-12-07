package node

import (
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func moduleToolCatalog(entries []moduleapi.ToolMeta) map[string]moduleapi.ToolMeta {
	if len(entries) == 0 {
		return nil
	}
	catalog := make(map[string]moduleapi.ToolMeta, len(entries))
	for _, entry := range entries {
		if _, exists := catalog[entry.Name]; !exists {
			catalog[entry.Name] = entry
		}
	}
	return catalog
}

type moduleTurnCatalog struct {
	presentation *canonical.Presentation
}

// Only tools admitted to this turn contribute discovery labels or history
// presentation. Static declarations do not make a tool available.
func (c *moduleTurnCatalog) add(tool *engine.Tool, catalog map[string]moduleapi.ToolMeta) {
	meta := catalog[tool.Definition.Name]
	display := meta.Display
	if display == nil {
		display = tool.Display
	}
	spec := moduleapi.ToolSpec{Presentation: meta.Presentation, Grouping: meta.Grouping, Display: display}
	meta = spec.Meta()
	tool.Display = display
	if display != nil {
		tool.SearchLabels = spec.SearchLabels()
	}
	if c.presentation == nil {
		c.presentation = &canonical.Presentation{
			Tools:     map[string]protocol.ToolPresentation{},
			Groupings: map[string]protocol.ToolGrouping{},
			Displays:  map[string]protocol.ToolDisplay{},
		}
	}
	name := tool.Definition.Name
	c.presentation.Tools[name], c.presentation.Groupings[name] = meta.Presentation, meta.Grouping
	if display != nil {
		c.presentation.Displays[name] = *display
	}
}
