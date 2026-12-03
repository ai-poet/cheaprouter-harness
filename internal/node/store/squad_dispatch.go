package store

import (
	"context"
	"database/sql"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func squadRecipient(input protocol.ConversationInput) *protocol.ConversationReferenceTarget {
	for _, ref := range input.References {
		if ref.Target.Kind == "team" {
			return &ref.Target
		}
	}
	return nil
}

func validateSquadRecipient(session protocol.Session, target protocol.ConversationReferenceTarget) error {
	if session.Association.IsDirectoryDiscussion() {
		return fault(protocol.ErrorCodePermissionDenied, "the directory recipient is fixed")
	}
	ref, ok := dispatchValue[protocol.TeamReference](target.Data)
	if !ok || ref.ID == (protocol.TeamID{}) || ref.Revision == 0 {
		return invalid("team recipient requires a team ID and revision")
	}
	if session.Delegation != nil || session.Config.Resource != nil && session.Config.Assistant == nil {
		return fault(protocol.ErrorCodePermissionDenied, "team dispatch requires a parent conversation that can delegate")
	}
	return nil
}

// The selected team's roster belongs to this turn alone. The parent still
// uses its own model, worktree and permissions to collect the child results.
func captureSquadRecipient(ctx context.Context, db *sql.Conn, node protocol.NodeID, session protocol.Session, request protocol.Request, target protocol.ConversationReferenceTarget) (protocol.RoleSnapshot, error) {
	if request.Plugin != nil {
		return protocol.RoleSnapshot{}, fault(protocol.ErrorCodePermissionDenied, "team dispatch requires a native controller")
	}
	if err := validateSquadRecipient(session, target); err != nil {
		return protocol.RoleSnapshot{}, err
	}
	ref, _ := dispatchValue[protocol.TeamReference](target.Data)
	team, err := ReadSelectedTeam(ctx, db, protocol.TeamSelection{ID: ref.ID, Revision: &ref.Revision})
	if err != nil {
		return protocol.RoleSnapshot{}, err
	}
	roster, err := readTeamRoster(ctx, db, *team, nil)
	if err != nil {
		return protocol.RoleSnapshot{}, err
	}
	if len(roster.Profiles) == 0 {
		return roster, invalid("selected team has no members")
	}
	roster.Instructions = session.Roles.Instructions
	for _, role := range roster.Profiles {
		if team.Model != nil && effectiveRoleModel(roster, role) == nil {
			roster.Models[role.ID] = *team.Model
		}
	}
	return completeRoleSnapshot(ctx, db, node, roster, nil)
}

func rejectSquadGuidance(input protocol.ConversationInput) error {
	if squadRecipient(input) != nil {
		return fault(protocol.ErrorCodePermissionDenied, "a team recipient requires a separate turn")
	}
	return nil
}

func sameSquadRecipient(before, after protocol.ConversationInput) bool {
	a, b := squadRecipient(before), squadRecipient(after)
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	x, _ := dispatchValue[protocol.TeamReference](a.Data)
	y, _ := dispatchValue[protocol.TeamReference](b.Data)
	return x == y
}
