package engine

import (
	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/trace"
)

func (r *Runtime) scopeTrace(call *fantasy.Call, language fantasy.LanguageModel, x *execution, binding model.Binding, purpose canonical.Purpose) *trace.Scope {
	// Private notebook text can appear in either direction of a model
	// exchange. Do not retain a prompt trace for those exchanges.
	if !r.db.TraceEnabled() || findTool(x.tools, readBotMemory) != nil || findTool(x.tools, saveBotMemory) != nil {
		return nil
	}
	provider, ok := model.TraceProvider(language, binding)
	if !ok {
		return nil
	}
	if call.ProviderOptions == nil {
		call.ProviderOptions = fantasy.ProviderOptions{}
	}
	scope := &trace.Scope{Profile: r.profile, Session: x.inv.Session.ID.String(), Turn: x.inv.Run.Turn.String(), Purpose: string(purpose), Provider: provider, Enabled: r.db.TraceEnabled, GatewayEnabled: r.db.TraceGatewayEnabled}
	call.ProviderOptions[trace.ProviderKey] = scope
	return scope
}
