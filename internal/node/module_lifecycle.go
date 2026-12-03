package node

import (
	"context"
	"errors"
	"fmt"

	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
)

type registeredModule struct {
	id      string
	catalog map[string]moduleapi.ToolMeta
	service moduleapi.ModuleService
}

// Register the entire assembly before opening any services or touching the profile.
func registerModules(modules []moduleapi.Module) ([]registeredModule, error) {
	if len(modules) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(modules))
	registered := make([]registeredModule, 0, len(modules))
	for i, module := range modules {
		if module == nil {
			return nil, fmt.Errorf("nil native module at index %d", i)
		}
		id := module.ID()
		if id == "" {
			return nil, fmt.Errorf("empty native module ID at index %d", i)
		}
		if _, duplicate := seen[id]; duplicate {
			return nil, fmt.Errorf("duplicate native module %q", id)
		}
		seen[id] = struct{}{}
		registered = append(registered, registeredModule{id: id})
	}
	return registered, nil
}

func (node *Node) openModuleServices() error {
	for i := range node.registeredModules {
		entry := &node.registeredModules[i]
		var service moduleapi.ModuleService
		var err error
		switch provider := node.modules.Modules[i].(type) {
		case moduleapi.DirectoryTurnServiceProvider:
			service, err = provider.OpenDirectoryTurnService(node.ctx, node.profile.Ownership.Path, nodeModuleHost{node: node, moduleID: entry.id})
		case moduleapi.ModuleServiceProvider:
			service, err = provider.OpenModuleService(node.ctx, node.profile.Ownership.Path)
		default:
			continue
		}
		if err != nil {
			return fmt.Errorf("open native module %q: %w", entry.id, err)
		}
		if service == nil {
			return fmt.Errorf("native module %q opened a nil service", entry.id)
		}
		entry.service = service
	}
	return nil
}

func (node *Node) closeModuleServices() error {
	var failures []error
	for i := len(node.registeredModules) - 1; i >= 0; i-- {
		entry := &node.registeredModules[i]
		if entry.service != nil {
			if err := entry.service.Close(); err != nil {
				failures = append(failures, fmt.Errorf("close native module %q: %w", entry.id, err))
			}
			entry.service = nil
		}
	}
	return errors.Join(failures...)
}

// No scheduler or command lane has started yet, so Stop cannot join them.
func (node *Node) abortModuleStartup() error {
	node.agent.BeginStop()
	node.cancel()
	moduleErr := node.closeModuleServices()
	node.closeAuth()
	terminalErr := node.terminals.Close()
	portErr := node.ports.Close()
	taskErr := node.tasks.Close(context.Background())
	knowledgeErr := node.closeKnowledge()
	node.externalBrowser.Shutdown()
	pluginErr := node.closePlugins()
	node.detachLogging()
	node.telemetry.Close()
	workspaceErr := node.closeWorkspace()
	node.power.Close()
	return errors.Join(moduleErr, terminalErr, portErr, taskErr, knowledgeErr, pluginErr, workspaceErr, node.profile.Close())
}
