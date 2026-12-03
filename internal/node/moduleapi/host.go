package moduleapi

import (
	"context"
	"encoding/json"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/prompt"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// WorkspaceToolConfig configures one native tool backed by a workspace operation.
type WorkspaceToolConfig struct {
	// ArtifactPackage identifies the compile-time owner of a session artifact operation.
	ArtifactPackage protocol.PluginReference
	Spec            ToolSpec
	Instruction     string
	// TurnInstruction maps to the engine tool's TurnSection.
	TurnInstruction prompt.Part
	PrepareArgs     func(ctx context.Context, args json.RawMessage) (json.RawMessage, error)
	FormatResult    func(ctx context.Context, args json.RawMessage, result engine.ToolResult) engine.ToolResult
}

// ScopedToolConfig configures one native tool backed by a scoped Node operation.
type ScopedToolConfig struct {
	Spec        ToolSpec
	Instruction string
	// TurnInstruction maps to the engine tool's TurnSection.
	TurnInstruction prompt.Part
	PrepareArgs     func(ctx context.Context, args json.RawMessage) (json.RawMessage, error)
}

// ProjectSession is a read-only project conversation with an excerpt of its
// latest public assistant reply.
type ProjectSession struct {
	Session protocol.Session
	Reply   string
}

// MaxProjectSessions bounds one Host.ListProjectSessions call.
const MaxProjectSessions = store.MaxProjectSessions

// Host exposes scoped Node execution services to native modules.
type Host interface {
	WorkspaceTool(inv *store.AgentInvocation, cfg WorkspaceToolConfig) (engine.Tool, error)
	ScopedTool(inv *store.AgentInvocation, cfg ScopedToolConfig) (engine.Tool, error)

	LocalNodeID() protocol.NodeID
	Now() time.Time
	CurrentUser(ctx context.Context) (protocol.User, error)
	ProjectExists(ctx context.Context, id string) (bool, error)
	CheckProjectAccess(ctx context.Context, project protocol.ProjectID, manage bool) error
	CheckSessionAccess(ctx context.Context, session protocol.SessionID) error
	ReadSession(ctx context.Context, session protocol.SessionID) (protocol.Session, error)
	ReadProjectCatalog(ctx context.Context) (protocol.ProjectsCatalog, error)

	ListTeams(ctx context.Context) ([]protocol.TeamProfile, error)
	PutTeam(ctx context.Context, team protocol.TeamProfile, expectedRevision uint64) (protocol.TeamProfile, error)
	ListRoles(ctx context.Context) ([]protocol.RoleProfile, error)
	PutRole(ctx context.Context, role protocol.RoleProfile, expectedRevision uint64) (protocol.RoleProfile, error)

	PublishNotification(ctx context.Context, draft protocol.NotificationDraft) (protocol.NotificationNotice, error)
	ResolveModel(ctx context.Context, model string, effort *protocol.Effort, config *protocol.SessionConfig) (protocol.SessionConfig, error)

	// ListProjectSessions returns up to limit (at most MaxProjectSessions)
	// top-level conversations the current user may access, newest first.
	ListProjectSessions(ctx context.Context, project protocol.ProjectID, limit int) ([]ProjectSession, error)
}
