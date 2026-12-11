package node

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestAgentToolsOmitSessionApplyOnFixedRosterSessions(t *testing.T) {
	t.Parallel()

	n := &Node{}
	projID := protocol.NewProjectID()
	hasTool := func(tools []string, want string) bool {
		for _, name := range tools {
			if name == want {
				return true
			}
		}
		return false
	}
	toolNames := func(t *testing.T, assoc *protocol.ConversationAssociation) []string {
		t.Helper()
		inv := &store.AgentInvocation{
			Worktree: protocol.Worktree{Project: &projID},
			Session: protocol.Session{
				ID:          protocol.NewSessionID(),
				Association: assoc,
			},
		}
		tools, err := n.agentTools(inv)
		if err != nil {
			t.Fatalf("agentTools: %v", err)
		}
		names := make([]string, len(tools))
		for i, tool := range tools {
			names[i] = tool.Definition.Name
		}
		return names
	}

	// Ordinary project session keeps apply_agents and apply_team.
	plain := toolNames(t, nil)
	if !hasTool(plain, "apply_agents") || !hasTool(plain, "apply_team") {
		t.Fatalf("ordinary project session missing apply tools: %v", plain)
	}

	// Fixed-roster sessions (directory discussions) must NOT offer apply_agents/apply_team.
	for _, tc := range []struct {
		name  string
		assoc *protocol.ConversationAssociation
	}{
		{"directory_bot", &protocol.ConversationAssociation{Namespace: protocol.DirectoryNamespace, Kind: protocol.DirectoryBot, Directory: protocol.DirectoryBot, ID: protocol.NewRoleID().String()}},
		{"directory_team", &protocol.ConversationAssociation{Namespace: protocol.DirectoryNamespace, Kind: protocol.DirectoryTeam, Directory: protocol.DirectoryTeam, ID: protocol.NewTeamID().String()}},
	} {
		names := toolNames(t, tc.assoc)
		if hasTool(names, "apply_agents") || hasTool(names, "apply_team") {
			t.Fatalf("%s must omit apply_agents/apply_team, got %v", tc.name, names)
		}
	}
}
