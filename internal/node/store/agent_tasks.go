package store

import (
	"context"
	"database/sql"
	"strings"
	"unicode"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func startSession(ctx context.Context, db *sql.Conn, node protocol.NodeID, profile string, caller protocol.NodeID, request protocol.Request, module string) (protocol.Output, []protocol.Event, error) {
	draft := *request.Command.Data.(*protocol.ConversationStart)
	var session protocol.Session
	var changes []protocol.Event
	var err error
	if requestsDirectory(draft.Association) {
		id, err := prepareContactStart(ctx, db, &draft, draft.ReuseExisting)
		if err != nil {
			return protocol.Output{}, nil, commandFailed("session_prepare", err)
		}
		if id != (protocol.SessionID{}) {
			session, err = ReadSession(ctx, db, id)
			if err != nil {
				return protocol.Output{}, nil, commandFailed("session_read", err)
			}
		} else {
			effective, err := startSessionConfig(ctx, db, draft)
			if err != nil {
				return protocol.Output{}, nil, commandFailed("session_config", err)
			}
			session, changes, err = createContactSession(ctx, db, node, profile, draft, effective, nil)
			if err != nil {
				return protocol.Output{}, nil, commandFailed("session_create", err)
			}
		}
	} else {
		if draft.ReuseExisting {
			return protocol.Output{}, nil, invalid("session reuse requires a directory discussion")
		}
		session, err = createOrdinaryStartSession(ctx, db, node, profile, draft)
		if err != nil {
			return protocol.Output{}, nil, err
		}
	}
	if err = validateAgentInput(draft.Message); err != nil {
		return protocol.Output{}, nil, commandFailed("session_prepare", err)
	}
	if err = validateAgentReferences(ctx, db, session, draft.Message, nil); err != nil {
		return protocol.Output{}, nil, commandFailed("session_prepare", err)
	}
	turn, err := admitTurn(ctx, db, node, caller, request, session, protocol.ConversationRunKindTask, true, module)
	if err != nil {
		return protocol.Output{}, nil, commandFailed("session_queue", err)
	}
	if err = bindAgentAttachments(ctx, db, turn.ID, session.Worktree, draft.Message.Attachments); err != nil {
		return protocol.Output{}, nil, commandFailed("session_attachments", err)
	}
	session, err = ReadSession(ctx, db, session.ID)
	if err != nil {
		return protocol.Output{}, nil, commandFailed("session_read", err)
	}
	return protocol.Output{Kind: "queued_turn", Data: turn}, append(changes, protocol.Event{Kind: "task_started", Data: protocol.EventTaskStartedPayload{Session: &session, Turn: turn}}), nil
}

func createOrdinaryStartSession(ctx context.Context, db *sql.Conn, node protocol.NodeID, profile string, draft protocol.ConversationStart) (protocol.Session, error) {
	effective, err := startSessionConfig(ctx, db, draft)
	if err != nil {
		return protocol.Session{}, commandFailed("session_config", err)
	}
	if draft.Association != nil {
		if err := validateSessionAssociation(*draft.Association); err != nil {
			return protocol.Session{}, commandFailed("session_prepare", err)
		}
	}
	roles, err := captureStartRoles(ctx, db, node, draft)
	if err != nil {
		return protocol.Session{}, commandFailed("session_roles", err)
	}
	output, _, err := createSession(ctx, db, node, profile, protocol.CommandCreateSessionPayload{Project: draft.Project, Worktree: draft.Worktree, Config: &effective}, roles)
	if err != nil {
		return protocol.Session{}, commandFailed("session_create", err)
	}
	session := output.Data.(protocol.Session)
	if draft.Association != nil {
		association := *draft.Association
		association.Directory = ""
		if err := insertSessionAssociation(ctx, db, session.ID, association); err != nil {
			return protocol.Session{}, commandFailed("session_association", err)
		}
	}
	output, _, err = renameSession(ctx, db, protocol.CommandRenameSessionPayload{Session: session.ID, ExpectedRevision: session.Revision, Title: draft.Title})
	if err != nil {
		return protocol.Session{}, commandFailed("session_rename", err)
	}
	return output.Data.(protocol.Session), nil
}

func captureStartRoles(ctx context.Context, db *sql.Conn, node protocol.NodeID, draft protocol.ConversationStart) (protocol.RoleSnapshot, error) {
	if draft.Role != nil {
		initial := protocol.DefaultRoleSnapshot()
		initial.Models = draft.Models
		return SelectSessionRoles(ctx, db, node, initial, []protocol.RoleReference{*draft.Role})
	}
	return CaptureSessionRoles(ctx, db, node, draft.Execution, draft.Team, draft.Models)
}

func submitTask(ctx context.Context, db *sql.Conn, node, caller protocol.NodeID, request protocol.Request) (protocol.Output, []protocol.Event, error) {
	if request.Plugin != nil {
		return protocol.Output{}, nil, fault(protocol.ErrorCodePermissionDenied, "task submission requires a native controller")
	}
	input := request.Command.Data.(*protocol.CommandSubmitTaskPayload)
	session, err := ReadSession(ctx, db, input.Session)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	if input.ExpectedRevision != nil {
		if err = checkRevision(session.Revision, *input.ExpectedRevision); err != nil {
			return protocol.Output{}, nil, err
		}
	}
	if err = validateAgentInput(input.Message); err != nil {
		return protocol.Output{}, nil, err
	}
	if err = validateAgentReferences(ctx, db, session, input.Message, nil); err != nil {
		return protocol.Output{}, nil, err
	}
	turn, err := admitAgentTurn(ctx, db, node, caller, request, session, protocol.ConversationRunKindTask, true)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	if err = bindAgentAttachments(ctx, db, turn.ID, session.Worktree, input.Message.Attachments); err != nil {
		return protocol.Output{}, nil, err
	}
	activity, err := readActivity(ctx, db, session.ID)
	return protocol.Output{Kind: "queued_turn", Data: turn}, []protocol.Event{{Kind: "turn_queued", Data: protocol.EventTurnQueuedPayload{Activity: &activity, Turn: turn}}}, err
}

func validateSessionAssociation(association protocol.ConversationAssociation) error {
	label := func(value string) bool {
		if value == "" || len(value) > 64 {
			return false
		}
		for _, character := range value {
			if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-' || character == '_' || character == '.' {
				continue
			}
			return false
		}
		return true
	}
	if !label(association.Namespace) || !label(association.Kind) || strings.TrimSpace(association.ID) == "" || len(association.ID) > 256 || strings.TrimSpace(association.ID) != association.ID || strings.ContainsFunc(association.ID, unicode.IsControl) {
		return invalid("session association is invalid")
	}
	return nil
}
