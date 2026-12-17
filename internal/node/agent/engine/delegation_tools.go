package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const childAttachmentsSchema = `"attachments":{"type":"array","items":{"type":"string"},"maxItems":8,"uniqueItems":true,"description":"Exact attachment IDs from this turn's Attachment references to send to a same-worktree child. Include only files needed for this task. Omitted: forward IDs explicitly mentioned in the task or message. Pass [] to send none."}`

const spawnSchema = `{"type":"object","additionalProperties":false,"required":["task"],"properties":{` + childAttachmentsSchema + `,"session":{"type":"string","pattern":"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},"role":{"type":["string","null"]},"task":{"type":"string"},"title":{"type":"string","minLength":1},"background":{"type":"boolean"},"worktree":{"type":["string","null"]}}}`
const listSubagentsSchema = `{"type":"object","additionalProperties":false,"properties":{"before":{"type":"string","pattern":"^[1-9][0-9]{0,18}$","description":"Use next_before from the preceding page"},"limit":{"type":"integer","minimum":1,"maximum":50,"default":20}}}`

func delegationAvailable(x *execution) bool {
	return x.inv.Session.Delegation == nil && (x.inv.Turn.Config.Resource == nil || x.inv.Turn.Config.Assistant != nil) && x.inv.Turn.Roles.Execution == protocol.ConversationExecutionTeam
}

func (r *Runtime) delegationTools(x *execution) []Tool {
	if !delegationAvailable(x) {
		return nil
	}
	deferred := x.inv.Turn.Config.Mode != protocol.WorkModeFlagship && len(selectedRoles(x.inv.Message)) == 0 && !selectedSquad(x.inv.Message)
	var values []Tool
	for _, name := range []string{"spawn_agent", "guide_agent", "wait_agent"} {
		schema := spawnSchema
		if name == "guide_agent" {
			schema = `{"type":"object","properties":{` + childAttachmentsSchema + `,"session":{"type":"string"},"message":{"type":"string","minLength":1}},"required":["session","message"],"additionalProperties":false}`
		}
		if name == "wait_agent" {
			schema = `{"type":"object","properties":{"session":{"type":"string"},"turn":{"type":"string","description":"Exact execution from list_subagents or a completion notice; omit for the current execution"}},"required":["session"],"additionalProperties":false}`
		}
		tool := jsonTool(name, delegationDescriptions[name], schema, false, false, func(ctx context.Context, call canonical.ToolRequest) ToolResult {
			if ctx.Err() != nil || x.ctx.Err() != nil {
				return invalidTool("delegation is no longer active")
			}
			switch name {
			case "spawn_agent":
				return r.spawnChild(x, call, call.Arguments)
			case "guide_agent":
				return r.guideChild(x, call, call.Arguments)
			default:
				return r.waitChild(x, call)
			}
		})
		if name != "wait_agent" {
			tool.ExecutePrepared = func(ctx context.Context, call canonical.ToolRequest, arguments json.RawMessage) ToolResult {
				if ctx.Err() != nil || x.ctx.Err() != nil {
					return invalidTool("delegation is no longer active")
				}
				if name == "guide_agent" {
					return r.guideChild(x, call, arguments)
				}
				return r.spawnChild(x, call, arguments)
			}
		}
		tool.Delegation = true
		tool.Deferred = deferred
		values = append(values, tool)
	}
	list := jsonTool("list_subagents", delegationDescriptions["list_subagents"], listSubagentsSchema, true, true, func(ctx context.Context, call canonical.ToolRequest) ToolResult {
		if ctx.Err() != nil || x.ctx.Err() != nil {
			return invalidTool("delegation is no longer active")
		}
		var options store.SubagentListOptions
		if err := protocol.DecodeObject(call.Arguments, &options, nil, true); err != nil {
			return invalidTool("invalid subagent list arguments")
		}
		var page store.SubagentPage
		if err := r.db.Read(ctx, func(db *sql.Conn) error {
			var e error
			page, e = store.ListSubagents(ctx, db, x.inv.Run.Turn, options)
			return e
		}); err != nil {
			return toolFault(err)
		}
		return ToolResult{Value: page}
	})
	list.Deferred = deferred
	list.SearchLabels = []string{"子代理", "查看", "续接", "恢复"}
	return append(values, list)
}

func selectedRoles(input protocol.ConversationInput) []protocol.RoleReference {
	var roles []protocol.RoleReference
	for _, ref := range input.References {
		if ref.Target.Kind == "agent" {
			raw, _ := json.Marshal(ref.Target.Data)
			var role protocol.RoleReference
			if json.Unmarshal(raw, &role) == nil {
				roles = append(roles, role)
			}
		}
	}
	return roles
}

func selectedSquad(input protocol.ConversationInput) bool {
	return slices.ContainsFunc(input.References, func(ref protocol.ConversationReference) bool { return ref.Target.Kind == "team" })
}

func (r *Runtime) selectedAgent(x *execution, state store.AgentState) (bool, error) {
	// A directory mention already selected the executing speaker at admission.
	if x.inv.Session.Association.IsDirectoryDiscussion() && x.inv.Run.Speaker != nil {
		return false, nil
	}
	addressed := selectedRoles(x.inv.Message)
	squad := selectedSquad(x.inv.Message)
	if len(addressed) == 0 && !squad {
		return false, nil
	}
	if !delegationAvailable(x) {
		return false, &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "selected recipient is unavailable in this turn"}
	}
	id := "sailry-selected-" + x.inv.Run.Turn.String()
	for _, record := range state.Records {
		if record.Turn != x.inv.Run.Turn {
			continue
		}
		if message := record.Message(); message != nil {
			for _, block := range message.Content {
				if call, ok := block.Data.(*canonical.ToolRequest); ok && (call.ID == id || strings.HasPrefix(call.ID, id+"-")) {
					return false, nil
				}
			}
		}
	}
	var roles []protocol.RoleProfile
	if squad {
		roles = x.inv.Turn.Roles.Profiles
		if x.inv.Turn.Roles.Team == nil || len(roles) == 0 {
			return false, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "selected team is absent from the frozen roster"}
		}
	} else {
		roles = make([]protocol.RoleProfile, 0, len(addressed))
		for _, selected := range addressed {
			at := slices.IndexFunc(x.inv.Turn.Roles.Profiles, func(role protocol.RoleProfile) bool {
				return role.ID == selected.ID && role.Revision == selected.Revision
			})
			if at < 0 {
				return false, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "selected role is absent from the frozen roster"}
			}
			roles = append(roles, x.inv.Turn.Roles.Profiles[at])
		}
	}
	task := x.inv.Message.Text
	if strings.TrimSpace(task) == "" {
		task = "Complete the request using the selected context"
	}
	blocks := make([]canonical.Block, 0, len(roles))
	for i, role := range roles {
		if err := store.CapturedRoleAvailability(x.inv.Turn.Roles, role); err != nil {
			return false, err
		}
		if reason := r.missingRoleRequirements(x, role).reason(); reason != "" {
			return false, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: fmt.Sprintf("selected role %q unavailable: %s", role.Key, reason)}
		}
		callID := id
		if i > 0 {
			callID = fmt.Sprintf("%s-%d", id, i)
		}
		arguments, _ := json.Marshal(map[string]any{"role": role.Key, "task": task})
		blocks = append(blocks, canonical.Block{Index: uint64(i), Kind: "tool_request", Data: &canonical.ToolRequest{ID: callID, Name: "spawn_agent", Arguments: arguments}})
	}
	// Record the whole wave before admitting children. Existing tool receipts,
	// foreground collection and the M7 child budget own its execution.
	record := canonical.NewRecord(x.inv.Run.Turn, "message", canonical.NewMessage(canonical.Assistant, blocks...), r.clock.Now())
	record.Provenance.Author = "assistant"
	return true, r.save(x.ctx, x.inv.Session.ID, record)
}

func (r *Runtime) delegationContext(x *execution, state store.AgentState) string {
	text := r.delegationRoster(x, state)
	// Catalog changes never rebase the captured turn; application names the
	// exact conversation revision it replaces.
	if x.inv.Session.Delegation == nil && (findTool(x.tools, "apply_agents") != nil || findTool(x.tools, "apply_team") != nil) {
		if text != "" {
			text += "\n"
		}
		text += fmt.Sprintf("Captured conversation revision: %d. Catalog changes do not change this turn's roster. Explicit application affects future admission only; use the exact inspected revision and never silently rebase a conflict.", x.inv.Turn.Revision)
	}
	return text
}

func (r *Runtime) roleRoster(x *execution) string {
	var roster, unavailable []string
	for _, role := range x.inv.Turn.Roles.Profiles {
		if err := store.CapturedRoleAvailability(x.inv.Turn.Roles, role); err != nil {
			unavailable = append(unavailable, role.Key+": "+err.Error())
		} else if reason := r.missingRoleRequirements(x, role).reason(); reason != "" {
			unavailable = append(unavailable, role.Key+": "+reason)
		} else {
			line := role.Key + " (" + role.Name + ")"
			if role.ReadOnly {
				line += " [read only]"
			}
			if purpose := strings.TrimSpace(role.Description); purpose != "" {
				line += ": " + purpose
			}
			roster = append(roster, line)
		}
	}
	text := "No usable roles for a new child."
	if len(roster) > 0 {
		text = "Usable role keys and responsibilities:\n" + strings.Join(roster, "\n")
	}
	if len(unavailable) != 0 {
		text += "\nUnavailable:\n" + strings.Join(unavailable, "\n")
	}
	if x.inv.Turn.Roles.Team != nil || strings.TrimSpace(x.inv.Turn.Roles.Instructions) != "" {
		text += "\nOmit the role only when the team permits an unnamed worker."
	}
	return text
}

func (r *Runtime) delegationRoster(x *execution, state store.AgentState) string {
	if !delegationAvailable(x) {
		return ""
	}
	text := r.roleRoster(x)
	spawn := findTool(x.tools, "spawn_agent")
	if spawn != nil && spawn.Delegation && x.inv.Turn.Config.Mode != protocol.WorkModeFlagship &&
		modelSupportsTools(x.inv.Provider, x.inv.Turn.Config.Model) {
		text += "\nHandle single lookups, small edits and tightly coupled work yourself unless the user or team explicitly requests delegation. " +
			"For larger tasks, use spawn_agent for a bounded, independent read-only research or analysis slice when that saves work. " +
			"Do not use scale-based delegation for shell commands, MCP or arbitrary plugin actions, or project writes. " +
			"Choose a matching role by its exact key and follow team instructions, including any restriction on unnamed workers. " +
			"Keep dependent steps and integration yourself; review the result before reporting it."
	}
	if list := findTool(x.tools, "list_subagents"); list != nil {
		text += "\nBefore reusing earlier delegated work, inspect list_subagents for exact IDs and status. Only continue a child when the user is continuing the same unfinished task and prior calls, receipts or other reliable evidence match its original scope. A title alone is not evidence. Reuse matching completed results as recorded; if needed, collect the result with wait_agent using the exact session and turn. Do not reopen running, queued or stopping work. Never resume a cancelled or separately stopped child without an explicit request to resume that child. Require the same request if an interruption could have been a deliberate stop; a missing stop reason is not proof otherwise."
		if list.Deferred && !slices.Contains(state.LoadedTools, "list_subagents") {
			text += "\nLoad it with tool_search using select:list_subagents."
		}
	}
	if spawn != nil && spawn.Deferred && !slices.Contains(state.LoadedTools, "spawn_agent") {
		return text + "\nLoad spawn_agent with tool_search to delegate."
	}
	if x.childBudget >= uint64(^uint32(0)) {
		return text + "\nConcurrency budget: no limit on children running at once in this conversation."
	}
	return text + fmt.Sprintf("\nConcurrency budget: up to %d children run at once in this conversation; later children queue in FIFO order.", x.childBudget)
}

// spawnChild admits a child for call. arguments are the ones that execute:
// the call's own, or those a package tool prepared from them.
func (r *Runtime) spawnChild(x *execution, call canonical.ToolRequest, arguments json.RawMessage) ToolResult {
	var args struct {
		Role       *string `json:"role"`
		Background bool    `json:"background"`
	}
	if json.Unmarshal(arguments, &args) != nil {
		return invalidTool("invalid delegation arguments")
	}
	if args.Role != nil {
		i := slices.IndexFunc(x.inv.Turn.Roles.Profiles, func(role protocol.RoleProfile) bool { return role.Key == *args.Role })
		if i < 0 {
			return invalidTool("unknown role: " + *args.Role + ". " + r.roleRoster(x))
		}
		if reason := r.missingRoleRequirements(x, x.inv.Turn.Roles.Profiles[i]).reason(); reason != "" {
			return invalidTool("role unavailable: " + reason)
		}
	}
	var selected *protocol.ConversationInput
	id := "sailry-selected-" + x.inv.Run.Turn.String()
	if call.ID == id || (selectedSquad(x.inv.Message) || len(selectedRoles(x.inv.Message)) > 1) && strings.HasPrefix(call.ID, id+"-") {
		copy := x.inv.Message
		copy.References = slices.DeleteFunc(slices.Clone(copy.References), func(ref protocol.ConversationReference) bool {
			return ref.Target.Kind == "agent" || ref.Target.Kind == "team"
		})
		if strings.TrimSpace(copy.Text) == "" && len(copy.References) == 0 && len(copy.Attachments) == 0 {
			copy.Text = "Complete the request using the selected context"
		}
		selected = &copy
	}
	return r.admitChild(x, arguments, args.Background, func(ctx context.Context, db *sql.Conn) (*store.AgentInvocation, []protocol.Event, error) {
		inv, events, err := store.DelegatePrepared(ctx, db, r.node, x.inv.Run.Turn, toolIdentity(call), arguments, selected, args.Background, r.clock.Now())
		return &inv, events, err
	})
}

// guideChild guides or resumes a child for call. arguments are the ones that
// execute: the call's own, or those a package tool prepared from them.
func (r *Runtime) guideChild(x *execution, call canonical.ToolRequest, arguments json.RawMessage) ToolResult {
	var state store.ChildState
	result := r.admitChild(x, arguments, false, func(ctx context.Context, db *sql.Conn) (*store.AgentInvocation, []protocol.Event, error) {
		var inv *store.AgentInvocation
		var events []protocol.Event
		var err error
		state, inv, events, err = store.GuideChild(ctx, db, r.node, x.inv.Run.Turn, toolIdentity(call), arguments, r.clock.Now())
		return inv, events, err
	})
	if result.Value == nil && result.Failure == nil {
		result.Value = map[string]any{"session": state.Run.Session, "turn": state.Run.Turn, "status": "queued"}
	}
	if value, ok := result.Value.(map[string]any); ok && state.Recipient != nil {
		value["recipient"] = *state.Recipient
	}
	return result
}

func (r *Runtime) waitChild(x *execution, call canonical.ToolRequest) ToolResult {
	var args struct {
		Session protocol.SessionID `json:"session"`
		Turn    *protocol.TurnID   `json:"turn"`
	}
	if json.Unmarshal(call.Arguments, &args) != nil {
		return invalidTool("invalid child control arguments")
	}
	window, cancel := context.WithCancel(x.ctx)
	defer cancel()
	deadline := make(chan struct{})
	go func() {
		if r.clock.Sleep(window, 150*time.Second) == nil {
			close(deadline)
		}
	}()
	for {
		changed := r.activitySignal()
		var state store.ChildState
		var guidance bool
		err := r.db.Read(x.ctx, func(db *sql.Conn) error {
			var err error
			state, err = store.ReadChildState(x.ctx, db, x.inv.Run.Turn, args.Session, args.Turn)
			if err != nil {
				return err
			}
			guidance, err = store.PendingGuidance(x.ctx, db, x.inv.Run.Turn)
			return err
		})
		if err != nil {
			return toolFault(err)
		}
		if !childPending(state.Run) {
			value := map[string]any{"session": state.Run.Session, "turn": state.Run.Turn, "status": state.Run.Status, "response": state.Response, "error": state.Run.Error}
			if state.TurnLimit {
				value["turn_limit"] = store.ChildTurnLimitSummary
				value["partial"] = true
			}
			var meta *map[string]json.RawMessage
			if len(state.FileRevisions) > 0 {
				raw, _ := json.Marshal(state.FileRevisions)
				meta = &map[string]json.RawMessage{canonical.FileChangesKey(state.Run.Worktree): raw}
			}
			return ToolResult{Meta: meta, Value: value, Collect: &collectedChild{session: args.Session, turn: state.Run.Turn}}
		}
		value := map[string]any{"session": state.Run.Session, "turn": state.Run.Turn, "status": state.Run.Status}
		if state.Paused && state.Run.Status == protocol.ConversationStatusQueued {
			value["paused"] = true
			return ToolResult{Value: value}
		}
		if guidance {
			value["guidance_pending"] = true
			return ToolResult{Value: value}
		}
		select {
		case <-x.ctx.Done():
			return toolFault(x.ctx.Err())
		case <-deadline:
			value["admitted"], value["pending"] = true, true
			return ToolResult{Value: value}
		case <-changed:
		}
	}
}

func childActive(status protocol.ConversationStatus) bool {
	return status == protocol.ConversationStatusQueued || status == protocol.ConversationStatusRunning || status == protocol.ConversationStatusStopping
}

// childPending reports whether a child's run is still to settle. A queued
// child stopped by a controller is cancelled first and finished by the next
// claim pass; its result is collected only once its record is closed.
func childPending(run protocol.ConversationRun) bool {
	return childActive(run.Status) || run.Status == protocol.ConversationStatusCancelled && run.FinishedMs == nil
}
