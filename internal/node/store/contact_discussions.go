package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// DefaultTeamContactID identifies the built-in default group directory contact
// whose members automatically track all configured roles.
const DefaultTeamContactID = protocol.DefaultTeamContactID

// DefaultGroupContactKey is the canonical contact key for the built-in default group.
const DefaultGroupContactKey = "team:" + DefaultTeamContactID

func isDefaultTeamDirectory(a *protocol.ConversationAssociation) bool {
	return a.IsDefaultTeamDiscussion()
}

func defaultGroupRoleModel(ctx context.Context, db *sql.Conn) (*protocol.RoleModel, error) {
	roles, err := ReadRoles(ctx, db)
	if err != nil {
		return nil, err
	}
	for _, role := range roles {
		if role.Model != nil && role.Model.Provider != (protocol.ProviderID{}) && strings.TrimSpace(role.Model.Model) != "" {
			cp := *role.Model
			return &cp, nil
		}
	}
	return nil, nil
}

func requestsDirectory(a *protocol.ConversationAssociation) bool {
	return a != nil && a.Namespace == protocol.DirectoryNamespace && a.RequestedDirectory != ""
}

// prepareContactStart resolves the recipient under the authenticated user,
// and binds the association only after verifying the current catalog.
func prepareContactStart(ctx context.Context, db *sql.Conn, draft *protocol.ConversationStart, reuseExisting bool) (protocol.SessionID, error) {
	if draft.Project != nil || draft.Worktree != nil {
		return protocol.SessionID{}, invalid("invalid directory discussion start")
	}
	return prepareScopedContactStart(ctx, db, draft, reuseExisting)
}

// Only Node's project-task admission can bind a project-scoped directory
// discussion. Public directory chat hints remain projectless.
func prepareScopedContactStart(ctx context.Context, db *sql.Conn, draft *protocol.ConversationStart, reuseExisting bool) (protocol.SessionID, error) {
	var zero protocol.SessionID
	a := draft.Association
	if !requestsDirectory(a) || a.Kind != a.RequestedDirectory ||
		draft.Config != nil && (draft.Config.Assistant != nil || draft.Config.Resource != nil) || draft.Model != nil {
		return zero, invalid("invalid directory discussion start")
	}
	var bound *protocol.ConversationAssociation
	var name string
	switch a.Kind {
	case protocol.DirectoryBot:
		if a.Bot == nil || *a.Bot == (protocol.RoleID{}) || a.Bot.String() != a.ID || a.Team != nil ||
			draft.Team != nil || draft.Role != nil && draft.Role.ID != *a.Bot {
			return zero, invalid("directory discussion does not match its Bot")
		}
		role, err := readUserConfiguration[protocol.RoleProfile](ctx, db, "roles", a.ID)
		if err != nil {
			return zero, err
		}
		if role == nil {
			return zero, fault(protocol.ErrorCodeNotFound, "directory Bot does not exist")
		}
		bound, name = protocol.NewBotDiscussion(role.ID), role.Name
		if draft.Role == nil {
			draft.Role = &protocol.RoleReference{ID: role.ID, Revision: role.Revision}
		}
	case protocol.DirectoryTeam:
		if a.ID == DefaultTeamContactID {
			if a.Team != nil || a.Bot != nil || draft.Role != nil || draft.Team != nil {
				return zero, invalid("directory discussion does not match the default group")
			}
			roles, err := ReadRoles(ctx, db)
			if err != nil {
				return zero, err
			}
			if len(roles) == 0 {
				return zero, fault(protocol.ErrorCodePermissionDenied, "no roles are configured")
			}
			bound, name = protocol.NewDefaultTeamDiscussion(), "Default group"
			break
		}
		if a.Team == nil || *a.Team == (protocol.TeamID{}) || a.Team.String() != a.ID || a.Bot != nil ||
			draft.Role != nil || draft.Team != nil && draft.Team.ID != *a.Team {
			return zero, invalid("directory discussion does not match its Team")
		}
		team, err := readUserConfiguration[protocol.TeamProfile](ctx, db, "teams", a.ID)
		if err != nil {
			return zero, err
		}
		if team == nil {
			return zero, fault(protocol.ErrorCodeNotFound, "directory Team does not exist")
		}
		bound, name = protocol.NewTeamDiscussion(team.ID), team.Name
		if draft.Team == nil {
			draft.Team = &protocol.TeamSelection{ID: team.ID}
		}
	default:
		return zero, invalid("unknown directory discussion kind")
	}
	draft.Execution = protocol.ConversationExecutionTeam
	bound.Directory, bound.RequestedDirectory = bound.RequestedDirectory, ""
	draft.Association = bound
	if strings.TrimSpace(draft.Title) == "" {
		draft.Title = name
	}
	if !reuseExisting {
		return zero, nil
	}
	ids, err := activeDirectorySessions(ctx, db, bound, draft.Project, draft.Worktree, true)
	if err != nil || len(ids) == 0 {
		return zero, err
	}
	return ids[0], nil
}

func activeDirectorySessions(ctx context.Context, db *sql.Conn, a *protocol.ConversationAssociation, project *protocol.ProjectID, worktree *protocol.WorktreeID, latest bool) ([]protocol.SessionID, error) {
	user, err := CurrentUser(ctx, db)
	if err != nil {
		return nil, err
	}
	query := `SELECT json_quote(s.id) FROM session_associations a JOIN sessions s ON s.id=a.session
WHERE a.namespace=?1 AND a.kind=?2 AND a.identity=?3 AND a.directory=?4 AND s.owner=?5
AND s.state='active'`
	args := []any{a.Namespace, a.Kind, a.ID, a.Directory, user.ID.String()}
	if project == nil {
		query += " AND s.project IS NULL"
	} else {
		query += " AND s.project=?6 AND s.worktree=?7"
		args = append(args, project.String(), worktree.String())
	}
	query += " ORDER BY s.rowid DESC"
	if latest {
		query += " LIMIT 1"
	}
	return readBodies[protocol.SessionID](ctx, db, query, args...)
}

func createContactSession(ctx context.Context, db *sql.Conn, node protocol.NodeID, profile string, draft protocol.ConversationStart, effective protocol.SessionConfig, forwarded *protocol.SessionProfile) (protocol.Session, []protocol.Event, error) {
	if effective.Assistant != nil || effective.Resource != nil {
		return protocol.Session{}, nil, invalid("a directory discussion requires a standalone configuration")
	}
	roles, err := captureStartRoles(ctx, db, node, draft)
	if err != nil {
		return protocol.Session{}, nil, err
	}
	previous, err := activeDirectorySessions(ctx, db, draft.Association, draft.Project, draft.Worktree, false)
	if err != nil {
		return protocol.Session{}, nil, err
	}
	out, _, err := createProfiledSession(ctx, db, node, profile, protocol.CommandCreateSessionPayload{Config: &effective, Project: draft.Project, Worktree: draft.Worktree}, forwarded, &roles)
	if err != nil {
		return protocol.Session{}, nil, err
	}
	session := out.Data.(protocol.Session)
	if err := insertSessionAssociation(ctx, db, session.ID, *draft.Association); err != nil {
		return protocol.Session{}, nil, err
	}
	out, _, err = renameSession(ctx, db, protocol.CommandRenameSessionPayload{Session: session.ID, ExpectedRevision: session.Revision, Title: draft.Title})
	if err != nil {
		return protocol.Session{}, nil, err
	}
	var events []protocol.Event
	for _, id := range previous {
		old, err := ReadSession(ctx, db, id)
		if err != nil {
			return protocol.Session{}, nil, err
		}
		// The standard archive guard protects pending, running, stopping, and
		// background work awaiting a follow-up. A busy transcript stays active.
		_, archived, err := archiveSession(ctx, db, protocol.CommandSetSessionArchivedPayload{Session: id, ExpectedRevision: old.Revision, Archived: true})
		var f *protocol.Fault
		if errors.As(err, &f) && f.Code == protocol.ErrorCodeBusy {
			continue
		}
		if err != nil {
			return protocol.Session{}, nil, err
		}
		events = append(events, archived...)
	}
	return out.Data.(protocol.Session), events, nil
}

func createDirectorySession(ctx context.Context, db *sql.Conn, node protocol.NodeID, profile string, input protocol.CommandCreateSessionPayload, forwarded *protocol.SessionProfile) (protocol.Output, []protocol.Event, error) {
	draft := protocol.ConversationStart{Project: input.Project, Worktree: input.Worktree, Config: input.Config, Association: input.Association, UseExplicitConfig: input.Config != nil}
	existing, err := prepareContactStart(ctx, db, &draft, input.ReuseExisting)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	if existing != (protocol.SessionID{}) {
		session, err := ReadSession(ctx, db, existing)
		return protocol.Output{Kind: "session", Data: session}, nil, err
	}
	effective, err := startSessionConfig(ctx, db, draft)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	session, events, err := createContactSession(ctx, db, node, profile, draft, effective, forwarded)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	return protocol.Output{Kind: "session", Data: session}, append(events, protocol.Event{Kind: "session_changed", Data: &session}), nil
}
