package store

import (
	"context"
	"database/sql"
	"slices"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func captureDiscussionSpeakers(ctx context.Context, db *sql.Conn, node protocol.NodeID, session protocol.Session, input protocol.ConversationInput, module string, background bool, settings *turnSettings) error {
	if !session.Association.IsDirectoryDiscussion() {
		return nil
	}
	turn := &settings.turn
	switch {
	case module != "":
		turn.InputSpeaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerSystem, ID: "module:" + module, Name: module}
	case background:
		turn.InputSpeaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerSystem, ID: "system:background"}
	default:
		user, err := CurrentUser(ctx, db)
		if err != nil {
			return err
		}
		turn.InputSpeaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerUser, ID: user.ID.String()}
	}
	a := session.Association
	var id protocol.RoleID
	if a.Directory == protocol.DirectoryBot && a.Bot != nil {
		id = *a.Bot
	} else if a.Directory == protocol.DirectoryTeam && (a.Team != nil || a.ID == DefaultTeamContactID) && len(turn.Roles.Profiles) != 0 {
		id = turn.Roles.Profiles[0].ID
		if lead := turn.Roles.Lead; lead != nil {
			id = *lead
		} else if turn.Roles.Team != nil {
			// Older captures can recover the Lead only at the same revision.
			team, err := readUserConfiguration[protocol.TeamProfile](ctx, db, "teams", a.ID)
			if err != nil {
				return err
			}
			if team != nil && team.Revision == turn.Roles.Team.Revision && team.EffectiveLead() != nil {
				id = *team.EffectiveLead()
			}
		}
		if recipient := discussionRecipient(input); recipient != nil {
			id = recipient.ID
		}
	}
	index := slices.IndexFunc(turn.Roles.Profiles, func(role protocol.RoleProfile) bool { return role.ID == id })
	if index < 0 {
		return invalid("discussion speaker is absent from the frozen roster")
	}
	role := turn.Roles.Profiles[index]
	speaker := &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerBot, ID: id.String(), Name: role.Name}
	if role.Appearance != nil {
		speaker.Portrait = role.Appearance.Icon
	}
	turn.Speaker = speaker
	if a.Directory != protocol.DirectoryTeam {
		return nil
	}
	config, provider, err := discussionModel(turn.Config, turn.Roles, role)
	if err != nil || provider == nil {
		return err
	}
	turn.Config = config
	if err := validateConfig(ctx, db, node, config); err != nil {
		return err
	}
	captured, err := captureTurnProvider(ctx, db, *provider, config.Model)
	if err != nil {
		return err
	}
	settings.provider, err = encode(captured)
	return err
}

func discussionModel(config protocol.SessionConfig, roster protocol.RoleSnapshot, role protocol.RoleProfile) (protocol.SessionConfig, *protocol.ConversationProvider, error) {
	model, provider, err := capturedRoleModel(roster, role)
	if err != nil || model == nil {
		return config, nil, err
	}
	config, err = roleModelConfig(config, *provider, *model)
	return config, provider, err
}

func discussionRecipient(input protocol.ConversationInput) *protocol.RoleReference {
	for _, ref := range input.References {
		if ref.Target.Kind == "agent" {
			if role, ok := dispatchValue[protocol.RoleReference](ref.Target.Data); ok {
				return &role
			}
		}
	}
	return nil
}

func sameDiscussionRecipient(before, after protocol.ConversationInput) bool {
	a, b := discussionRecipient(before), discussionRecipient(after)
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
