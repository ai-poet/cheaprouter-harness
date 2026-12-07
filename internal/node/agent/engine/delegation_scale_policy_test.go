package engine

import (
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestDelegationScalePolicyRespectsCapturedTools(t *testing.T) {
	for _, tc := range []struct {
		name         string
		setup        func(*execution)
		wantGuidance bool
		wantSpawn    bool
		wantDeferred bool
	}{
		{name: "Standard team", wantGuidance: true, wantSpawn: true, wantDeferred: true},
		{name: "directory Bot with default tools", setup: func(x *execution) {
			captureScalePolicyBot(x, nil)
		}, wantGuidance: true, wantSpawn: true, wantDeferred: true},
		{name: "directory Bot omits spawn", setup: func(x *execution) {
			captureScalePolicyBot(x, &[]protocol.PluginConversationTool{})
		}},
		{name: "model without tools", setup: func(x *execution) {
			x.inv.Provider.Models[0].Tools = false
		}, wantSpawn: true, wantDeferred: true},
		{name: "model-only execution", setup: func(x *execution) {
			x.inv.Turn.Roles.Execution = protocol.ConversationExecutionModel
		}},
		{name: "delegated child", setup: func(x *execution) {
			parent := &protocol.Delegation{Session: protocol.NewSessionID()}
			x.inv.Session.Delegation = &parent
		}},
		{name: "Collaborate keeps its own workflow", setup: func(x *execution) {
			x.inv.Turn.Config.Mode = protocol.WorkModeFlagship
		}, wantSpawn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, x := delegationFixture(t)
			if tc.setup != nil {
				tc.setup(x)
			}
			if err := f.r.captureTools(x); err != nil {
				t.Fatal(err)
			}
			spawn := findTool(x.tools, "spawn_agent")
			if (spawn != nil) != tc.wantSpawn || spawn != nil && spawn.Deferred != tc.wantDeferred {
				t.Fatalf("captured spawn_agent = %+v; want present=%t, deferred=%t", spawn, tc.wantSpawn, tc.wantDeferred)
			}
			guidance := f.r.delegationContext(x, store.AgentState{})
			for _, clause := range []string{
				"Handle single lookups, small edits and tightly coupled work yourself",
				"bounded, independent read-only research or analysis slice",
				"Do not use scale-based delegation for shell commands, MCP or arbitrary plugin actions, or project writes",
				"Choose a matching role by its exact key",
			} {
				if strings.Contains(guidance, clause) != tc.wantGuidance {
					t.Errorf("scale policy clause %q: want present=%t in %q", clause, tc.wantGuidance, guidance)
				}
			}
		})
	}
}

func captureScalePolicyBot(x *execution, tools *[]protocol.PluginConversationTool) {
	id := protocol.NewRoleID()
	association := protocol.NewBotDiscussion(id)
	association.Directory, association.RequestedDirectory = association.RequestedDirectory, ""
	x.inv.Session.Association = association
	x.inv.Run.Speaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerBot, ID: id.String(), Name: "Fixture Bot"}
	x.inv.Turn.Roles.Profiles = []protocol.RoleProfile{{ID: id, Key: "fixture", Name: "Fixture Bot", Tools: tools}}
	x.directoryBot = &x.inv.Turn.Roles.Profiles[0]
}
