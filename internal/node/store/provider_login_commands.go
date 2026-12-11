package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func StartSessionProvider(ctx context.Context, db *sql.Conn, draft protocol.ConversationStart) (protocol.ProviderID, error) {
	if requestsDirectory(draft.Association) {
		id, err := prepareContactStart(ctx, db, &draft, draft.ReuseExisting)
		if err != nil {
			return protocol.ProviderID{}, err
		}
		if id != (protocol.SessionID{}) {
			session, err := ReadSession(ctx, db, id)
			return session.Config.Provider, err
		}
	}
	config, err := startSessionConfig(ctx, db, draft)
	return config.Provider, err
}

// startSessionConfig is shared by login preflight and admission so both
// resolve the same provider for an explicit model or a catalog selection.
func startSessionConfig(ctx context.Context, db *sql.Conn, draft protocol.ConversationStart) (protocol.SessionConfig, error) {
	var base protocol.SessionConfig
	if draft.UseExplicitConfig && draft.Config == nil {
		return base, invalid("the selected configuration is required")
	}
	if draft.Model != nil && draft.Execution != protocol.ConversationExecutionModel {
		return base, invalid("a model selection requires model execution")
	}
	if draft.Execution == protocol.ConversationExecutionModel && (draft.Team != nil || len(draft.Models) != 0) {
		return base, invalid("model execution cannot select a delegation roster")
	}
	if draft.Role != nil && (draft.Execution != protocol.ConversationExecutionTeam || draft.Team != nil) {
		return base, invalid("role selection requires team execution without a selected team")
	}
	config := draft.Config
	if config == nil {
		defaults, err := ReadDefaults(ctx, db)
		if err != nil {
			return base, err
		}
		config = defaults.Config
	}
	model := draft.Model
	switch {
	case draft.Team != nil:
		team, err := ReadSelectedTeam(ctx, db, *draft.Team)
		if err != nil {
			return base, err
		}
		for id := range draft.Models {
			if !slices.Contains(team.Members, id) {
				return base, invalid("member model requires a role in the session roster")
			}
		}
		if !draft.UseExplicitConfig {
			model, err = teamStartModel(ctx, db, *team, draft.Models, config == nil)
			if err != nil {
				return base, err
			}
		}
	case draft.Role != nil:
		role, err := readSelectedRole(ctx, db, *draft.Role)
		if err != nil {
			return base, err
		}
		for id := range draft.Models {
			if id != role.ID {
				return base, invalid("member model requires a role in the session roster")
			}
		}
		if !draft.UseExplicitConfig {
			model = role.Model
			if override, ok := draft.Models[role.ID]; ok {
				model = &override
			}
		}
	case isDefaultTeamDirectory(draft.Association):
		if !draft.UseExplicitConfig {
			var err error
			model, err = defaultGroupRoleModel(ctx, db)
			if err != nil {
				return base, err
			}
		}
	}
	if config != nil {
		base = *config
	} else if model != nil {
		base = protocol.DefaultSessionConfig()
		base.Mode, base.Permission = protocol.WorkModeCode, protocol.PermissionAsk
	} else {
		return base, protocol.NewConfigurationFault(protocol.ConfigurationDefaultsMissing, "Node model defaults are not configured")
	}
	if model != nil {
		return applyStartModel(ctx, db, base, *model)
	}
	return base, nil
}

func teamStartModel(ctx context.Context, db *sql.Conn, team protocol.TeamProfile, overrides map[protocol.RoleID]protocol.RoleModel, needFallback bool) (*protocol.RoleModel, error) {
	models := teamMemberModels(team, overrides)
	model, err := teamLeadModel(ctx, db, team, models)
	if err != nil || model != nil || !needFallback {
		return model, err
	}
	lead := team.EffectiveLead()
	for _, id := range team.Members {
		if lead != nil && id == *lead {
			continue
		}
		model, err := teamMemberModel(ctx, db, id, models)
		if err != nil || model != nil {
			return model, err
		}
	}
	return nil, nil
}

func applyStartModel(ctx context.Context, db *sql.Conn, base protocol.SessionConfig, selection protocol.RoleModel) (protocol.SessionConfig, error) {
	if selection.Provider == (protocol.ProviderID{}) || strings.TrimSpace(selection.Model) == "" {
		return base, invalid("model selection requires a provider and model")
	}
	provider, err := listedRoleProvider(ctx, db, selection.Provider)
	if err != nil {
		return base, err
	}
	return roleModelConfig(base, provider, selection)
}

func PluginTransactionProviders(ctx context.Context, db *sql.Conn, request protocol.Request) ([]protocol.ProviderID, error) {
	if request.Plugin == nil {
		return nil, fault(protocol.ErrorCodePermissionDenied, "plugin transaction requires captured provenance")
	}
	input, err := providerPayload[protocol.CommandPluginTransactionPayload](request.Command)
	if err != nil || len(input.Operations) == 0 || len(input.Operations) > 64 {
		return nil, invalid("plugin transaction must contain 1 to 64 operations")
	}
	info, err := ReadPluginVersion(ctx, db, request.Plugin.Package)
	if err != nil {
		return nil, err
	}
	info.Summary.Enabled = true
	providers, seen := []protocol.ProviderID{}, map[protocol.ProviderID]bool{}
	for _, operation := range input.Operations {
		command, err := pluginTransactionCommand(operation, request.Plugin.Package)
		if err != nil {
			return nil, err
		}
		var session protocol.SessionID
		switch value := command.Data.(type) {
		case *protocol.CommandSubmitTurnPayload:
			session = value.Session
		case *protocol.CommandContinueTurnPayload:
			session = value.Session
		default:
			continue
		}
		// Only operations that need a provider are authorized in this read
		// phase. Other operations may depend on earlier writes in the atomic
		// transaction, which checks each command immediately before executing it.
		nested := request
		nested.Command = command
		if err := CheckPluginRequest(ctx, db, nested, info); err != nil {
			return nil, err
		}
		current, err := ReadSession(ctx, db, session)
		if err != nil {
			return nil, err
		}
		if provider := current.Config.Provider; !seen[provider] {
			providers, seen[provider] = append(providers, provider), true
		}
	}
	return providers, nil
}
