package store

import (
	"context"
	"database/sql"
	"slices"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// ValidateMarketBot validates and normalizes the same role and skill fields as
// the personal Bot store. A catalog is rejected before any part is published.
func ValidateMarketBot(draft protocol.RoleProfile, skills []protocol.RoleSkill) ([]protocol.RoleSkill, error) {
	draft.ID = protocol.RoleID{1} // Template identity is allocated at installation.
	if err := ValidateRole(draft); err != nil {
		return nil, err
	}
	if len(skills) > maxRoleSkillsPerBot {
		return nil, invalid("market bot exceeds maximum private skills limit")
	}
	seen := make(map[string]bool, len(skills))
	normalized := make([]protocol.RoleSkill, 0, len(skills))
	for _, raw := range skills {
		skill, err := ValidateRoleSkill(raw)
		if err != nil {
			return nil, err
		}
		if seen[skill.ID] || raw.Digest != "" && raw.Digest != skill.Digest {
			return nil, invalid("market bot skill has a duplicate identity or invalid digest")
		}
		seen[skill.ID] = true
		normalized = append(normalized, skill)
	}
	return normalized, nil
}

// InstallMarketBot applies a Node-verified template within the command
// savepoint. Catalog identity, not the editable role key, selects an update.
func InstallMarketBot(ctx context.Context, db *sql.Conn, draft protocol.RoleProfile, origin protocol.RoleCatalogOrigin, templateKey string, skills []protocol.RoleSkill, team *protocol.TeamReference) (protocol.Output, []protocol.Event, error) {
	roles, err := ReadRoles(ctx, db)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	var role protocol.RoleProfile
	var previous *protocol.RoleCatalogOrigin
	for _, current := range roles {
		if current.Catalog != nil && current.Catalog.ID == origin.ID {
			role, previous = current, current.Catalog
			break
		}
	}
	var changes []protocol.Event
	if previous == nil || previous.Digest != origin.Digest {
		var expected uint64
		if previous == nil {
			draft = newTemplateRole(draft, roles)
		} else {
			draft.ID, draft.Key, expected = role.ID, role.Key, role.Revision
			draft.Model, draft.Tools, draft.Skills = role.Model, role.Tools, role.Skills
		}
		origin.SkillDigests = make(map[string]string, len(skills))
		for _, skill := range skills {
			origin.SkillDigests[skill.ID] = skill.Digest
		}
		role, err = saveRole(ctx, db, draft, expected, templateKey, &origin)
		if err == nil && (len(skills) > 0 || previous != nil && len(previous.SkillDigests) > 0) {
			role, err = installMarketSkills(ctx, db, role, previous, skills)
		}
		if err != nil {
			return protocol.Output{}, nil, err
		}
		changes = append(changes, protocol.Event{Kind: "role_changed", Data: role})
	} else if err := CheckConfigurationEditable(ctx, db, "roles", role.ID.String()); err != nil {
		return protocol.Output{}, nil, err
	}
	if team != nil {
		changed, err := linkMarketBotTeam(ctx, db, role.ID, *team)
		if err != nil {
			return protocol.Output{}, nil, err
		}
		if changed != nil {
			changes = append(changes, protocol.Event{Kind: "team_changed", Data: *changed})
		}
	}
	return protocol.Output{Kind: "role", Data: role}, changes, nil
}

func installMarketSkills(ctx context.Context, db *sql.Conn, role protocol.RoleProfile, previous *protocol.RoleCatalogOrigin, skills []protocol.RoleSkill) (protocol.RoleProfile, error) {
	existing, err := ReadRoleSkills(ctx, db, role.ID)
	if err != nil {
		return role, err
	}
	var old map[string]string
	if previous != nil {
		old = previous.SkillDigests
	}
	total := len(skills)
	for _, skill := range existing {
		next, managed := role.Catalog.SkillDigests[skill.ID]
		switch {
		case managed && old[skill.ID] != skill.Digest && next != skill.Digest:
			return role, fault(protocol.ErrorCodeConflict, "market bot update would overwrite a personal skill")
		case !managed && old[skill.ID] == skill.Digest:
			if _, err := db.ExecContext(ctx, "DELETE FROM role_skills WHERE role=?1 AND skill_id=?2", role.ID.String(), skill.ID); err != nil {
				return role, err
			}
		case !managed:
			total++
		}
	}
	if total > maxRoleSkillsPerBot {
		return role, invalid("bot exceeds maximum private skills limit")
	}
	for _, skill := range skills {
		if skill.Origin == "" {
			skill.Origin = protocol.RoleSkillOriginPreinstalled
		}
		if err := writeRoleSkill(ctx, db, role.ID, skill, protocol.RoleSkillOriginPreinstalled); err != nil {
			return role, err
		}
	}
	return writeRoleSkillSummaries(ctx, db, role.ID, role)
}

func linkMarketBotTeam(ctx context.Context, db *sql.Conn, role protocol.RoleID, ref protocol.TeamReference) (*protocol.TeamProfile, error) {
	if err := CheckConfigurationEditable(ctx, db, "teams", ref.ID.String()); err != nil {
		return nil, err
	}
	team, err := readUserConfiguration[protocol.TeamProfile](ctx, db, "teams", ref.ID.String())
	if err != nil {
		return nil, err
	}
	if team == nil {
		return nil, fault(protocol.ErrorCodeNotFound, "team does not exist")
	}
	if slices.Contains(team.Members, role) {
		return nil, nil
	}
	team.Members = append(team.Members, role)
	saved, err := putTeam(ctx, db, *team, ref.Revision)
	return &saved, err
}
