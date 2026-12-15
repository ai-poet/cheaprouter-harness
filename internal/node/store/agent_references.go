package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type AgentHistorySource struct {
	Caller  protocol.NodeID
	Session protocol.SessionID
	Turn    protocol.TurnID
}
type agentReferenceList struct {
	Text           *string `json:"text"`
	Since          *int64  `json:"since_ms"`
	Until          *int64  `json:"until_ms"`
	Before         *uint64 `json:"before"`
	Revision       *string `json:"revision"`
	IncludeCurrent bool    `json:"include_current"`
	Limit          *uint16 `json:"limit"`
}
type agentReferenceRead struct {
	Session     protocol.SessionID `json:"session"`
	Before      *protocol.TurnID   `json:"before"`
	Turn        *protocol.TurnID   `json:"turn"`
	Revision    *uint64            `json:"revision"`
	BeforeEntry *uint64            `json:"before_entry"`
	Limit       *uint64            `json:"limit"`
}
type agentReferenceSearch struct {
	Session       protocol.SessionID `json:"session"`
	Text          string             `json:"text"`
	CaseSensitive bool               `json:"case_sensitive"`
	Before        *uint64            `json:"before"`
	Revision      *uint64            `json:"revision"`
	Limit         *uint16            `json:"limit"`
}

func ReadAgentReference(ctx context.Context, db *sql.Conn, node protocol.NodeID, source AgentHistorySource, kind string, arguments json.RawMessage) (json.RawMessage, error) {
	run, err := activeAgentRun(ctx, db, source.Turn)
	if err != nil {
		return nil, err
	}
	var caller []byte
	if err = db.QueryRowContext(ctx, "SELECT caller FROM turns WHERE id=?1", source.Turn.String()).Scan(&caller); err != nil {
		return nil, err
	}
	if run.Session != source.Session || string(caller) != string(source.Caller[:]) {
		return nil, fault(protocol.ErrorCodePermissionDenied, "history read does not belong to this invocation")
	}
	session, err := ReadSession(ctx, db, source.Session)
	if err != nil {
		return nil, err
	}
	// A delegated worker is a separate session. Its history tools retain
	// the originating contact's scope even though the worker has no binding.
	if session.Project == nil && session.Delegation != nil && *session.Delegation != nil {
		parent, err := ReadSession(ctx, db, (*session.Delegation).Session)
		if err != nil {
			return nil, err
		}
		session.Association = parent.Association
	}
	visible := func(target protocol.SessionID) error {
		if err := CheckSessionAccess(ctx, db, target); err != nil {
			return err
		}
		other, e := ReadSession(ctx, db, target)
		if e != nil {
			return e
		}
		if !sameProject(other.Project, session.Project) {
			return fault(protocol.ErrorCodeWrongTarget, "conversation belongs to another project")
		}
		if sameHistoryContact(session, other) {
			return nil
		}
		// Only a structured reference in trusted user-submitted input grants an
		// exception. Automatic continuations, notices, delegated turns and
		// module- or system-authored inputs cannot widen contact scope.
		if historyReferenceEligible(run, session) {
			trusted, err := trustedHistoryTargets(ctx, db, source.Turn)
			if err != nil {
				return err
			}
			if slices.Contains(trusted, target) {
				input, err := queuedInvocationInput(ctx, db, source.Turn)
				if err != nil {
					return err
				}
				if slices.Contains(historyTargets(input.Message), target) {
					return nil
				}
			}
		}
		return fault(protocol.ErrorCodePermissionDenied, "conversation is outside this contact's history")
	}
	switch kind {
	case "list_sessions":
		var options agentReferenceList
		if err = protocol.DecodeObject(arguments, &options, []string{}, true); err != nil {
			return nil, invalid("invalid session directory arguments")
		}
		return readAgentDirectory(ctx, db, node, session, options)
	case "read_session":
		var options agentReferenceRead
		if err = protocol.DecodeObject(arguments, &options, []string{"session"}, true); err != nil {
			return nil, invalid("invalid session history arguments")
		}
		if err = visible(options.Session); err != nil {
			return nil, err
		}
		limit := uint64(5)
		if options.Limit != nil {
			limit = *options.Limit
		}
		if limit == 0 || limit > 9007199254740991 {
			return nil, invalid("history limit must be a positive safe integer")
		}
		if err = checkReferenceRevision(ctx, db, options.Session, options.Revision, options.Before != nil || options.Turn != nil); err != nil {
			return nil, err
		}
		if options.Turn != nil {
			if options.Before != nil {
				return nil, invalid("turn reads use before_entry")
			}
			history, e := ReadConversationTurn(ctx, db, options.Session, *options.Turn, *options.Revision, options.BeforeEntry, uint16(min(limit, 100)))
			if e != nil {
				return nil, e
			}
			return boundedReferenceTurn(ctx, db, options.Session, history)
		}
		if options.BeforeEntry != nil {
			return nil, invalid("entry cursor requires a turn")
		}
		history, e := ReadConversation(ctx, db, options.Session, options.Before, uint16(min(limit, 100)))
		if e != nil {
			return nil, e
		}
		return boundedReferenceConversation(ctx, db, options.Session, history)
	case "search_session":
		var options agentReferenceSearch
		if err = protocol.DecodeObject(arguments, &options, []string{"session", "text"}, true); err != nil {
			return nil, invalid("invalid session search arguments")
		}
		if err = visible(options.Session); err != nil {
			return nil, err
		}
		if err = checkReferenceRevision(ctx, db, options.Session, options.Revision, options.Before != nil); err != nil {
			return nil, err
		}
		limit := uint16(20)
		if options.Limit != nil {
			limit = *options.Limit
		}
		page, e := searchAgentConversation(ctx, db, options.Session, protocol.ConversationSearchQuery{Text: options.Text, CaseSensitive: options.CaseSensitive, Before: options.Before, Limit: limit})
		if e != nil {
			return nil, e
		}
		return encode(page)
	}
	return nil, invalid("unknown session history query")
}

// Directory identity is stable across model and roster changes. Other
// conversations continue to use the ordinary user and project boundary.
func historyContact(source protocol.Session) protocol.ConversationAssociation {
	if source.Project == nil && source.Association.IsDirectoryDiscussion() {
		return *source.Association
	}
	return protocol.ConversationAssociation{}
}

func sameAssociationIdentity(a, b protocol.ConversationAssociation) bool {
	return a.Namespace == b.Namespace && a.Kind == b.Kind && a.ID == b.ID
}

const historyInputPrefix = "history.direct_input:"

func historyInputKey(turn protocol.TurnID) string {
	return historyInputPrefix + turn.String()
}

func historyTargets(input protocol.ConversationInput) []protocol.SessionID {
	var targets []protocol.SessionID
	for _, ref := range input.References {
		if ref.Target.Kind == "session" {
			if id, ok := protocol.DataAs[protocol.SessionID](ref.Target.Data); ok {
				targets = append(targets, id)
			}
		}
	}
	return targets
}

// Missing, legacy whole-message and malformed records grant no exception.
func trustedHistoryTargets(ctx context.Context, db *sql.Conn, turn protocol.TurnID) ([]protocol.SessionID, error) {
	var body []byte
	err := db.QueryRowContext(ctx, "SELECT body FROM agent_state WHERE owner='node' AND key=?1", historyInputKey(turn)).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var targets []protocol.SessionID
	if json.Unmarshal(body, &targets) != nil || len(targets) > 32 {
		return nil, nil
	}
	for i, id := range targets {
		if id == (protocol.SessionID{}) || slices.Contains(targets[:i], id) {
			return nil, nil
		}
	}
	return targets, nil
}

func forgetHistoryInput(ctx context.Context, db *sql.Conn, turn protocol.TurnID) error {
	_, err := db.ExecContext(ctx, "DELETE FROM agent_state WHERE owner='node' AND key=?1", historyInputKey(turn))
	return err
}

// Forks and rewind backups share the original turn. Removed sessions retain
// their history rows, but only a live history can still inherit trusted targets.
func pruneHistoryInputs(ctx context.Context, db *sql.Conn) error {
	_, err := db.ExecContext(ctx, `DELETE FROM agent_state
		WHERE owner='node' AND substr(key,1,length(?1))=?1 AND key NOT IN (
			SELECT ?1 || h.turn FROM conversation_turns h JOIN sessions s ON s.id=h.session
			WHERE s.state!='removed'
		)`, historyInputPrefix)
	return err
}

// Read the previous input before an edit overwrites either the pending
// request or the captured message. A text-only edit is not consent to
// references supplied by a plugin, even when the labels have changed.
func recordHistoryInputSource(ctx context.Context, db *sql.Conn, caller protocol.NodeID, request protocol.Request, run protocol.ConversationRun, session protocol.Session) error {
	var previous *protocol.TurnID
	switch v := request.Command.Data.(type) {
	case *protocol.CommandEditQueuedTurnPayload:
		previous = &v.Turn
	case *protocol.CommandReplaceTurnPayload:
		previous = &v.Turn
	case *protocol.CommandSubmitTurnPayload:
		previous = v.RetryOf
	case *protocol.ConversationStart, *protocol.CommandSubmitTaskPayload, *protocol.CommandQueueTurnPayload, *protocol.CommandGuideTurnPayload, *protocol.CommandResolveQuestionPayload:
	default:
		// Background deliveries and continuations set run metadata after insertion.
		return nil
	}
	user, verified := UserFromContext(ctx)
	var targets []protocol.SessionID
	if verified && user.Local && request.Plugin == nil && historyReferenceEligible(run, session) {
		input, err := agentInput(request.Command)
		if err != nil {
			return err
		}
		targets = historyTargets(input)
		if previous != nil && len(targets) != 0 {
			if request.Command.Kind == "submit_turn" {
				if _, err = visibleAgentRun(ctx, db, session.ID, *previous); err != nil {
					return err
				}
			}
			before, err := queuedInvocationInput(ctx, db, *previous)
			if err != nil {
				return err
			}
			trusted, err := trustedHistoryTargets(ctx, db, *previous)
			if err != nil {
				return err
			}
			old := historyTargets(before.Message)
			targets = slices.DeleteFunc(targets, func(id protocol.SessionID) bool {
				return slices.Contains(old, id) && !slices.Contains(trusted, id)
			})
		}
	}
	if request.Command.Kind == "edit_queued_turn" {
		if err := forgetHistoryInput(ctx, db, run.Turn); err != nil {
			return err
		}
	}
	if len(targets) == 0 {
		return nil
	}
	body, err := encode(targets)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO agent_state(owner,key,body)
		SELECT 'node',?1,?2 FROM node WHERE singleton=1 AND identity=?3`, historyInputKey(run.Turn), body, caller[:])
	return err
}

func historyReferenceEligible(run protocol.ConversationRun, session protocol.Session) bool {
	return run.Kind == protocol.ConversationRunKindTask &&
		session.Delegation == nil &&
		run.TurnOrigin == nil &&
		run.Module == "" &&
		!run.Notice &&
		!run.InputReadOnly() &&
		run.Continuation == nil
}

func sameHistoryContact(source, target protocol.Session) bool {
	a := historyContact(source)
	return a.Directory == "" || source.ID == target.ID ||
		target.Association != nil && a.Directory == target.Association.Directory && sameAssociationIdentity(a, *target.Association)
}

func sameProject(a, b *protocol.ProjectID) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
func checkReferenceRevision(ctx context.Context, db *sql.Conn, session protocol.SessionID, expected *uint64, required bool) error {
	if required && expected == nil {
		return invalid("history continuations require a revision")
	}
	if expected != nil {
		actual, err := historyRevision(ctx, db, session)
		if err != nil {
			return err
		}
		return checkRevision(actual, *expected)
	}
	return nil
}
func referenceCursorSession(ctx context.Context, db *sql.Conn, before uint64, source protocol.Session) error {
	if before == 0 || before > math.MaxInt64 {
		return invalid("session directory bounds are invalid")
	}
	var text string
	if err := db.QueryRowContext(ctx, "SELECT id FROM sessions WHERE rowid=?1 AND state!='removed'", before).Scan(&text); errors.Is(err, sql.ErrNoRows) {
		return fault(protocol.ErrorCodeNotFound, "session cursor is unavailable")
	} else if err != nil {
		return err
	}
	id, err := protocol.ParseSessionID(text)
	if err != nil {
		return err
	}
	if err := CheckSessionAccess(ctx, db, id); err != nil {
		return err
	}
	session, err := ReadSession(ctx, db, id)
	if err != nil {
		return err
	}
	if !sameProject(session.Project, source.Project) {
		return fault(protocol.ErrorCodeWrongTarget, "conversation belongs to another project")
	}
	if !sameHistoryContact(source, session) {
		return fault(protocol.ErrorCodePermissionDenied, "session cursor is outside this contact's history")
	}
	return nil
}

// validateAgentReferences checks every reference of an input before its turn
// is admitted. captured names the packages of an already admitted turn, whose
// config and roster the session then carries; a new turn resolves the current
// packages.
func validateAgentReferences(ctx context.Context, db *sql.Conn, session protocol.Session, message protocol.ConversationInput, captured []protocol.PluginReference) error {
	var targets []string
	var recipient string
	multiAgent := session.Delegation == nil && !session.Association.IsDirectoryDiscussion()
	agentIDs := map[protocol.RoleID]bool{}
	for _, reference := range message.References {
		target, err := encode(reference.Target)
		if err != nil {
			return err
		}
		if strings.TrimSpace(reference.Label) == "" || len(reference.Label) > 512 || slices.Contains(targets, string(target)) {
			return invalid("references require distinct targets and bounded labels")
		}
		targets = append(targets, string(target))
		kind := reference.Target.Kind
		if session.Config.Resource != nil && session.Config.Assistant == nil && kind != "database" && kind != "ssh" && kind != "session" && kind != "attachment" {
			return fault(protocol.ErrorCodePermissionDenied, "connection conversations only accept connection references")
		}
		switch kind {
		case "plugin":
			name, _ := protocol.DataAs[string](reference.Target.Data)
			if err = validateReferencedPlugin(ctx, db, session, name, nil, captured); err != nil {
				return err
			}
		case "skill":
			skill, _ := protocol.DataAs[protocol.ConversationReferenceTargetSkillPayload](reference.Target.Data)
			if err = validateReferencedPlugin(ctx, db, session, skill.Package, &skill.Name, captured); err != nil {
				return err
			}

		case "file", "directory":
			path, _ := protocol.DataAs[string](reference.Target.Data)
			if err = core.CheckFilePath(path); err != nil {
				return err
			}
		case "agent":
			if recipient == "agent" {
				if !multiAgent {
					return invalid("select one role from the frozen session roster")
				}
			} else if recipient != "" {
				return invalid("select at most one agent or team recipient")
			}
			selected, _ := protocol.DataAs[protocol.RoleReference](reference.Target.Data)
			if agentIDs[selected.ID] {
				return invalid("references require distinct targets and bounded labels")
			}
			agentIDs[selected.ID] = true
			index := slices.IndexFunc(session.Roles.Profiles, func(profile protocol.RoleProfile) bool {
				return profile.ID == selected.ID && profile.Revision == selected.Revision
			})
			if index >= 0 {
				if err := CapturedRoleAvailability(session.Roles, session.Roles.Profiles[index]); err != nil {
					return err
				}
			} else if isDefaultTeamDirectory(session.Association) && session.Profile == nil {
				role, err := readSelectedRole(ctx, db, selected)
				if err != nil {
					return invalid("select one role from the frozen session roster")
				}
				effective := role.Model
				if override, ok := session.Roles.Models[role.ID]; ok {
					effective = &override
				}
				if effective != nil {
					provider, err := listedRoleProvider(ctx, db, effective.Provider)
					if err != nil {
						return err
					}
					if err := validateRoleModel(provider, *effective); err != nil {
						return err
					}
				}
			} else {
				return invalid("select one role from the frozen session roster")
			}
			recipient = "agent"
		case "team":
			if recipient != "" {
				return invalid("select at most one agent or team recipient")
			}
			if err := validateSquadRecipient(session, reference.Target); err != nil {
				return err
			}
			recipient = "team"
		case "session":
			id, _ := protocol.DataAs[protocol.SessionID](reference.Target.Data)
			target, err := ReadSession(ctx, db, id)
			if err != nil {
				return err
			}
			if err := CheckSessionAccess(ctx, db, id); err != nil {
				return err
			}
			if !sameProject(target.Project, session.Project) {
				return fault(protocol.ErrorCodeWrongTarget, "conversation belongs to another project")
			}
		case "attachment":
			id, _ := protocol.DataAs[protocol.AttachmentID](reference.Target.Data)
			if !slices.Contains(message.Attachments, id) {
				return invalid("attachment references require an attachment of the same input")
			}
		}
	}
	return nil
}

// validateReferencedPlugin admits a plugin or skill reference only for a
// package the turn freezes that an agent can use.
func validateReferencedPlugin(ctx context.Context, db *sql.Conn, session protocol.Session, name string, skill *string, captured []protocol.PluginReference) error {
	references := captured
	if captured == nil {
		var err error
		if references, err = captureTurnPlugins(ctx, db, session.Config.Assistant); err != nil {
			return err
		}
	}
	index := slices.IndexFunc(references, func(reference protocol.PluginReference) bool { return reference.Name == name })
	if index < 0 {
		return invalid("referenced plugin is disabled or unavailable")
	}
	var scope protocol.PluginScope
	var skills []protocol.PluginSkill
	if info, err := ReadPluginVersion(ctx, db, references[index]); err == nil {
		skills = info.Skills
		if info.Extension != nil {
			scope = info.Extension.Scope
		}
	} else {
		// Before the first inventory a turn freezes the bundled packages.
		catalog, e := operations.Bundled()
		if e != nil {
			return e
		}
		bundled := slices.IndexFunc(catalog.Packages, func(value operations.Package) bool {
			return value.Reference.Name == references[index].Name && value.Reference.Digest == references[index].Digest
		})
		if bundled < 0 {
			return err
		}
		scope, skills = catalog.Packages[bundled].Scope, catalog.Packages[bundled].Skills
	}
	if scope == protocol.PluginScopeDesktop {
		return invalid("desktop-only plugins cannot be referenced by an agent")
	}
	if skill != nil && !slices.ContainsFunc(skills, func(candidate protocol.PluginSkill) bool { return candidate.Name == *skill }) {
		return invalid("referenced skill is unavailable in this plugin version")
	}
	return nil
}
