package node

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type nodeModuleHost struct {
	node        *Node
	moduleID    string
	turnSession protocol.SessionID
	turnCaller  protocol.NodeID
}

var _ moduleapi.Host = nodeModuleHost{}
var _ moduleapi.SessionApprovalHost = nodeModuleHost{}

func (h nodeModuleHost) WorkspaceTool(inv *store.AgentInvocation, cfg moduleapi.WorkspaceToolConfig) (engine.Tool, error) {
	op := cfg.Spec.Operation
	if op == "" || operations.ScopedOperation(op) || storageOperation(op) || knowledgeOperation(op) {
		return engine.Tool{}, connectionFault(protocol.ErrorCodeInvalidRequest, "operation is not a workspace tool")
	}
	// Artifacts continue to use the captured package and its existing approval
	// checks. An assembled module does not acquire an installed package's grants.
	if cfg.ArtifactPackage != (protocol.PluginReference{}) &&
		(!strings.HasPrefix(string(op), "artifacts.") || !slices.Contains(inv.Turn.Plugins, cfg.ArtifactPackage)) {
		return engine.Tool{}, permissionDenied()
	}
	if op == protocol.ToolOperationWriteArtifact && (cfg.ArtifactPackage.Name == "" || inv.Session.Delegation != nil) {
		return engine.Tool{}, permissionDenied()
	}
	declaration := moduleOperation(cfg.Spec)
	declaration.Owner = cfg.ArtifactPackage
	tool, err := h.node.buildWorkspaceTool(declaration, inv, nativeToolConfig{
		moduleID: h.moduleID, prepareArgs: cfg.PrepareArgs, formatResult: cfg.FormatResult,
	})
	return finishModuleOperation(tool, err, cfg.Spec, cfg.Instruction, cfg.TurnInstruction)
}

func (h nodeModuleHost) ScopedTool(inv *store.AgentInvocation, cfg moduleapi.ScopedToolConfig) (engine.Tool, error) {
	if !operations.ScopedOperation(cfg.Spec.Operation) {
		return engine.Tool{}, connectionFault(protocol.ErrorCodeInvalidRequest, "operation is not a scoped tool")
	}
	tool, err := h.node.buildScopedTool(moduleOperation(cfg.Spec), inv, nativeToolConfig{moduleID: h.moduleID, prepareArgs: cfg.PrepareArgs})
	return finishModuleOperation(tool, err, cfg.Spec, cfg.Instruction, cfg.TurnInstruction)
}

func (h nodeModuleHost) LocalNodeID() protocol.NodeID { return h.node.ID() }

func (h nodeModuleHost) Now() time.Time {
	if h.node.moduleClock != nil {
		return h.node.moduleClock.Now()
	}
	return time.Now()
}

// A module call uses the verified principal in the invocation context, not the
// store's local-user fallback for trusted maintenance.
func readModuleHost[T any](ctx context.Context, h nodeModuleHost, read func(context.Context, *sql.Conn) (T, error)) (T, error) {
	var value T
	if _, ok := store.UserFromContext(ctx); !ok {
		return value, permissionDenied()
	}
	err := h.node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		var err error
		value, err = read(ctx, db)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return value, nil
}

func (h nodeModuleHost) CurrentUser(ctx context.Context) (protocol.User, error) {
	return readModuleHost(ctx, h, store.CurrentUser)
}

func (h nodeModuleHost) ProjectExists(ctx context.Context, id string) (bool, error) {
	return readModuleHost(ctx, h, func(ctx context.Context, db *sql.Conn) (bool, error) {
		projects, err := store.ReadProjects(ctx, db)
		if err != nil {
			return false, err
		}
		for _, project := range projects {
			if strings.EqualFold(project.ID.String(), id) {
				return true, nil
			}
		}
		return false, nil
	})
}

func (h nodeModuleHost) CheckProjectAccess(ctx context.Context, project protocol.ProjectID, manage bool) error {
	_, err := readModuleHost(ctx, h, func(ctx context.Context, db *sql.Conn) (struct{}, error) {
		return struct{}{}, store.CheckPresentProjectAccess(ctx, db, project, manage)
	})
	return err
}

func (h nodeModuleHost) CheckSessionAccess(ctx context.Context, session protocol.SessionID) error {
	_, err := readModuleHost(ctx, h, func(ctx context.Context, db *sql.Conn) (struct{}, error) {
		return struct{}{}, store.CheckPresentSessionAccess(ctx, db, session)
	})
	return err
}

func (h nodeModuleHost) ReadSession(ctx context.Context, session protocol.SessionID) (protocol.Session, error) {
	return readModuleHost(ctx, h, func(ctx context.Context, db *sql.Conn) (protocol.Session, error) {
		if err := store.CheckSessionAccess(ctx, db, session); err != nil {
			return protocol.Session{}, err
		}
		return store.ReadSession(ctx, db, session)
	})
}

func (h nodeModuleHost) ReadProjectCatalog(ctx context.Context) (protocol.ProjectsCatalog, error) {
	return readModuleHost(ctx, h, func(ctx context.Context, db *sql.Conn) (protocol.ProjectsCatalog, error) {
		catalog := protocol.DefaultProjectsCatalog()
		var err error
		catalog.Projects, err = store.ReadProjects(ctx, db)
		if err != nil {
			return catalog, err
		}
		catalog.Worktrees, err = store.ReadWorktrees(ctx, db)
		return catalog, err
	})
}

func (h nodeModuleHost) ListTeams(ctx context.Context) ([]protocol.TeamProfile, error) {
	return readModuleHost(ctx, h, store.ReadTeams)
}

func (h nodeModuleHost) PutTeam(ctx context.Context, team protocol.TeamProfile, expectedRevision uint64) (protocol.TeamProfile, error) {
	return writeModuleTeamCommand[protocol.TeamProfile](ctx, h, protocol.Command{
		Kind: "put_team", Data: &protocol.CommandPutTeamPayload{Team: team, ExpectedRevision: expectedRevision},
	})
}

func (h nodeModuleHost) ListRoles(ctx context.Context) ([]protocol.RoleProfile, error) {
	return readModuleHost(ctx, h, store.ReadRoles)
}

func (h nodeModuleHost) PutRole(ctx context.Context, role protocol.RoleProfile, expectedRevision uint64) (protocol.RoleProfile, error) {
	return writeModuleTeamCommand[protocol.RoleProfile](ctx, h, protocol.Command{
		Kind: "put_role", Data: &protocol.CommandPutRolePayload{Role: role, ExpectedRevision: expectedRevision},
	})
}

func writeModuleTeamCommand[T any](ctx context.Context, h nodeModuleHost, command protocol.Command) (T, error) {
	return writeModuleHost(ctx, h, func(db *sql.Conn) (T, []protocol.Event, error) {
		output, events, err := store.ExecuteTeamCommand(ctx, db, command)
		if err != nil {
			var zero T
			return zero, nil, err
		}
		return output.Data.(T), events, nil
	})
}

func (h nodeModuleHost) PublishNotification(ctx context.Context, draft protocol.NotificationDraft) (protocol.NotificationNotice, error) {
	return writeModuleHost(ctx, h, func(db *sql.Conn) (protocol.NotificationNotice, []protocol.Event, error) {
		notice, err := store.PublishModuleNotification(ctx, db, draft, h.Now())
		if err != nil {
			return protocol.NotificationNotice{}, nil, err
		}
		return notice, []protocol.Event{{Kind: "notification_changed", Data: notice}}, nil
	})
}

// Native writes commit their canonical changes and event records atomically,
// then signal observers just as Node commands do.
func writeModuleHost[T any](ctx context.Context, h nodeModuleHost, update func(*sql.Conn) (T, []protocol.Event, error)) (T, error) {
	var value T
	if _, ok := store.UserFromContext(ctx); !ok {
		return value, permissionDenied()
	}
	unlock := h.node.agent.LockPublication()
	var events []protocol.Event
	err := h.node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error {
		var err error
		value, events, err = update(db)
		if err != nil {
			return err
		}
		_, err = store.RecordEvents(ctx, db, h.LocalNodeID(), events)
		return err
	})
	if err == nil {
		h.node.publish()
	}
	unlock()
	if err != nil {
		var zero T
		return zero, err
	}
	h.node.NotifyConfigurationFollow(events)
	return value, nil
}

func (h nodeModuleHost) ResolveModel(ctx context.Context, model string, effort *protocol.Effort, config *protocol.SessionConfig) (protocol.SessionConfig, error) {
	return readModuleHost(ctx, h, func(ctx context.Context, db *sql.Conn) (protocol.SessionConfig, error) {
		_, resolved, err := store.ResolvePluginModel(ctx, db, model, effort, config)
		return resolved, err
	})
}

func (h nodeModuleHost) ListProjectSessions(ctx context.Context, project protocol.ProjectID, limit int) ([]moduleapi.ProjectSession, error) {
	return readModuleHost(ctx, h, func(ctx context.Context, db *sql.Conn) ([]moduleapi.ProjectSession, error) {
		sessions, err := store.ListProjectSessions(ctx, db, project, limit)
		if err != nil {
			return nil, err
		}
		values := make([]moduleapi.ProjectSession, len(sessions))
		for i, session := range sessions {
			values[i] = moduleapi.ProjectSession{Session: session.Session, Reply: session.Reply}
		}
		return values, nil
	})
}

func (h nodeModuleHost) ListPendingSessionApprovals(ctx context.Context, session protocol.SessionID) ([]moduleapi.PendingSessionApproval, error) {
	if err := h.checkModuleApprovalCaller(ctx); err != nil {
		return nil, err
	}
	var values []moduleapi.PendingSessionApproval
	err := h.node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		rows, err := store.ListPendingSessionApprovals(ctx, db, session)
		if err != nil {
			return err
		}
		values = make([]moduleapi.PendingSessionApproval, 0, len(rows))
		for _, row := range rows {
			values = append(values, moduleapi.PendingSessionApproval(row))
		}
		return nil
	})
	return values, err
}

func (h nodeModuleHost) ResolveSessionApproval(ctx context.Context, session protocol.SessionID, approval protocol.ApprovalID, decision protocol.ConversationDecision) (protocol.ConversationApproval, error) {
	if err := h.checkModuleApprovalCaller(ctx); err != nil {
		return protocol.ConversationApproval{}, err
	}
	if h.turnSession != (protocol.SessionID{}) && h.turnSession == session {
		return protocol.ConversationApproval{}, &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "cannot resolve approvals for the module's own session"}
	}
	if decision.Kind != "deny" {
		return protocol.ConversationApproval{}, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "modules may only deny approvals"}
	}
	return h.node.resolveModuleApproval(ctx, protocol.CommandResolveApprovalPayload{Session: session, Approval: approval, Decision: decision})
}
