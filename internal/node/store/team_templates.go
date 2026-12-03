package store

import (
	"context"
	"database/sql"
	"slices"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// The command's transaction covers all catalog writes and events. Existing
// Bots with matching keys keep their configuration and identities.
func installTeamTemplate(ctx context.Context, db *sql.Conn, key string) (protocol.Output, []protocol.Event, error) {
	templates := protocol.TeamTemplates()
	index := slices.IndexFunc(templates, func(t protocol.TeamTemplate) bool { return t.Key == key })
	if index < 0 {
		return protocol.Output{}, nil, invalid("unknown team template")
	}
	teams, err := ReadTeams(ctx, db)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	for _, team := range teams {
		if team.Key == key {
			if err := CheckConfigurationEditable(ctx, db, "teams", team.ID.String()); err != nil {
				return protocol.Output{}, nil, err
			}
			return protocol.Output{Kind: "team", Data: team}, nil, nil
		}
	}
	roles, err := ReadRoles(ctx, db)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	ids := make(map[string]protocol.RoleID, len(roles))
	for _, role := range roles {
		ids[role.Key] = role.ID
	}
	template := templates[index]
	team := protocol.DefaultTeamProfile()
	team.ID, team.Key, team.Name, team.Description = protocol.NewTeamID(), template.Key, template.Name, template.Description
	var events []protocol.Event
	for _, role := range template.Roles {
		id, found := ids[role.Key]
		if !found {
			role.ID = protocol.NewRoleID()
			saved, err := saveRole(ctx, db, role, 0, role.Key, nil)
			if err != nil {
				return protocol.Output{}, nil, err
			}
			id = saved.ID
			ids[role.Key] = id
			events = append(events, protocol.Event{Kind: "role_changed", Data: saved})
		}
		team.Members = append(team.Members, id)
	}
	team.Lead = team.EffectiveLead()
	saved, err := saveTeam(ctx, db, team, 0, template.Key)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	return protocol.Output{Kind: "team", Data: saved}, append(events, protocol.Event{Kind: "team_changed", Data: saved}), nil
}
