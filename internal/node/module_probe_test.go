package node

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"charm.land/fantasy"
	hostassembly "github.com/ai-poet/cheaprouter-harness/internal/assembly/host"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	botsnode "github.com/ai-poet/cheaprouter-harness/modules/bots/node"
)

const probeListRoles = "list_roles"

// botsProbe observes the binding during real turn assembly and returns the
// module's tools unchanged.
type botsProbe struct{ moduleapi.Module }

func (probe botsProbe) ToolsForTurn(ctx context.Context, host moduleapi.Host, inv *store.AgentInvocation) ([]engine.Tool, error) {
	tools, err := probe.Module.ToolsForTurn(ctx, host, inv)
	if err != nil {
		return tools, err
	}
	if len(tools) != 1 || tools[0].Definition.Name != probeListRoles {
		return tools, fmt.Errorf("bots must contribute only %s", probeListRoles)
	}
	tool := tools[0]
	if binding := tool.Binding; binding == nil || binding.Module != "bots" || binding.Owner != (protocol.PluginReference{}) ||
		binding.Operation == nil || *binding.Operation != protocol.ToolOperationListRoles {
		return tools, fmt.Errorf("unexpected %s binding: %+v", probeListRoles, binding)
	}
	if !tool.Deferred || !tool.ReadOnly || tool.Approval {
		return tools, fmt.Errorf("%s policy: deferred=%t readOnly=%t approval=%t", probeListRoles, tool.Deferred, tool.ReadOnly, tool.Approval)
	}
	return tools, nil
}

func TestModuleProbeBotRoster(t *testing.T) {
	harness := hostassembly.Harness()
	if len(harness.Modules) != 0 {
		t.Fatal("the Desktop harness must not enable the probe by default")
	}
	bots := botsnode.Module()
	if catalog := bots.Catalog(); len(catalog) != 1 || catalog[0].Name != probeListRoles {
		t.Fatalf("bots catalog = %+v, want only %s", catalog, probeListRoles)
	}
	for _, enabled := range []bool{true, false} {
		name := "empty_assembly"
		assembly := moduleapi.Assembly{}
		if enabled {
			name = "with_bots"
			assembly = harness
			assembly.Modules = append(assembly.Modules, botsProbe{bots})
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			script := &agentToolScript{}
			script.reset(func(step int, _ map[string]string) [][3]string {
				switch {
				case step == 1:
					return [][3]string{{"discover", "tool_search", `{"query":"select:list_roles"}`}}
				case step == 2 && enabled:
					return [][3]string{{"roster", probeListRoles, `{}`}}
				default:
					return nil
				}
			})
			node, err := StartWithOptions(ctx, filepath.Join(t.TempDir(), "profile"), Options{
				Assembly: assembly, MCP: fixtureMCPOptions(),
				Model: func(context.Context, model.Binding) (fantasy.LanguageModel, error) { return script, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := node.Stop(context.Background()); err != nil {
					t.Error(err)
				}
			})
			role := protocol.DefaultRoleProfile()
			role.ID, role.Key, role.Name = protocol.NewRoleID(), "probe-role", "Probe role"
			role.Instructions = "Fixture instructions."
			commandFixture(t, node, protocol.Command{Kind: "put_role", Data: protocol.CommandPutRolePayload{Role: role}})
			core := commandFixture(t, node, protocol.Command{Kind: probeListRoles})
			if !slices.ContainsFunc(core.Data.([]protocol.RoleProfile), func(row protocol.RoleProfile) bool { return row.ID == role.ID }) {
				t.Fatalf("core role catalog omits the seeded role %s", role.ID)
			}
			config := workspaceTurnConfig(t, node)
			config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionAsk
			session := commandFixture(t, node, protocol.Command{Kind: "create_session", Data: protocol.CommandCreateSessionPayload{Config: &config}}).Data.(protocol.Session)
			turn := commandFixture(t, node, protocol.Command{Kind: "submit_turn", Data: protocol.CommandSubmitTurnPayload{
				Session: session.ID, ExpectedRevision: session.Revision, Message: protocol.ConversationInput{Text: "Discover and list the Bot roster."},
			}}).Data.(protocol.QueuedTurn)
			if run := waitDiagnosticTurn(t, ctx, node, turn.ID); run.Status != protocol.ConversationStatusCompleted {
				t.Fatalf("probe turn did not complete: %+v", run)
			}

			script.mu.Lock()
			defer script.mu.Unlock()
			var discovery struct {
				Tools []struct{ Name string }
			}
			if raw := script.results["discover"]; json.Unmarshal([]byte(raw), &discovery) != nil || discovery.Tools == nil {
				t.Fatalf("invalid tool_search result: %q", raw)
			}
			wantSteps := 2
			if enabled {
				wantSteps = 3
			}
			if len(script.offered) != wantSteps || slices.Contains(script.offered[0], probeListRoles) ||
				slices.Contains(script.offered[1], probeListRoles) != enabled {
				t.Fatalf("unexpected tool offers: %v", script.offered)
			}
			if !enabled {
				if len(discovery.Tools) != 0 {
					t.Fatalf("empty assembly matched the probe: %+v", discovery.Tools)
				}
				return
			}
			if len(discovery.Tools) != 1 || discovery.Tools[0].Name != probeListRoles {
				t.Fatalf("probe was not discovered: %+v", discovery.Tools)
			}
			// Compare the full command result in the existing scoped tool
			// representation, which encodes revisions as decimal strings.
			want, err := operations.ScopedOutput(protocol.ToolOperationListRoles, core)
			if err != nil {
				t.Fatal(err)
			}
			wantJSON, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			if got := script.results["roster"]; got != string(wantJSON) {
				t.Fatalf("module roster = %s, want core roster %s", got, wantJSON)
			}
		})
	}
}
