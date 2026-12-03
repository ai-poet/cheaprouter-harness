package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestModuleSessionApprovals(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const toolName = "approval_probe"
	const firstArgs = `{"label":"first"}`
	const secondArgs = `{"label":"second","detail":{"enabled":true}}`
	type invocation struct {
		ctx  context.Context
		host moduleapi.SessionApprovalHost
	}
	invocations := make(chan invocation, 2)
	var executions atomic.Int32
	module := turnModuleFixture{moduleFixture: "approval-probe", build: func(ctx context.Context, host moduleapi.Host, _ *store.AgentInvocation) ([]engine.Tool, error) {
		approvalHost, ok := host.(moduleapi.SessionApprovalHost)
		if !ok {
			return nil, errors.New("native host is missing session approvals")
		}
		tool, err := moduleapi.BuildCustomTool(moduleapi.ToolSpec{
			Name: toolName, Description: "Test the approval path.", Initial: true,
			Parameters: json.RawMessage(`{"type":"object","properties":{"label":{"type":"string"},"detail":{"type":"object"}}}`),
		}, "", func(context.Context, canonical.ToolRequest) engine.ToolResult {
			executions.Add(1)
			return engine.ToolResult{Value: "executed"}
		})
		if err != nil {
			return nil, err
		}
		select {
		case invocations <- invocation{ctx: ctx, host: approvalHost}:
			return []engine.Tool{tool}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	node, err := StartWithOptions(ctx, filepath.Join(t.TempDir(), "profile"), Options{
		MCP: fixtureMCPOptions(), Assembly: moduleapi.Assembly{Modules: []moduleapi.Module{module}},
		Model: func(context.Context, model.Binding) (fantasy.LanguageModel, error) {
			script := &agentToolScript{}
			script.reset(func(step int, _ map[string]string) [][3]string {
				switch step {
				case 1:
					return [][3]string{{"first", toolName, firstArgs}}
				case 2:
					return [][3]string{{"second", toolName, secondArgs}}
				default:
					return nil
				}
			})
			return script, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Stop(context.Background())
	config := workspaceTurnConfig(t, node)
	config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionAsk
	makeSession := func() protocol.Session {
		return commandFixture(t, node, protocol.Command{Kind: "create_session", Data: protocol.CommandCreateSessionPayload{Config: &config}}).Data.(protocol.Session)
	}
	target, other := makeSession(), makeSession()
	subscription, err := node.Subscribe(ctx, node.ID(), protocol.Topic{Kind: "node"})
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	submit := func(session protocol.Session, caller protocol.NodeID) invocation {
		t.Helper()
		req := protocol.NewRequest(node.ID(), protocol.Command{Kind: "submit_turn", Data: protocol.CommandSubmitTurnPayload{
			Session: session.ID, ExpectedRevision: session.Revision, Message: protocol.ConversationInput{Text: "Request fixture tool approvals."},
		}})
		if result := dispatchFixture(t, node, caller, req); result.Fault != nil {
			t.Fatal(result.Fault)
		}
		select {
		case call := <-invocations:
			return call
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return invocation{}
		}
	}
	wait := func() {
		t.Helper()
		if _, err := subscription.Next(ctx); err != nil {
			t.Fatal(err)
		}
	}
	awaitPending := func(call invocation, session protocol.SessionID, args string) protocol.ConversationApproval {
		t.Helper()
		for {
			listed, err := call.host.ListPendingSessionApprovals(call.ctx, session)
			if err != nil {
				t.Fatal(err)
			}
			if len(listed) != 0 {
				if len(listed) != 1 || listed[0].Approval.Session != session || listed[0].Approval.State != protocol.ConversationApprovalStatePending ||
					listed[0].Tool != toolName || string(listed[0].Arguments) != args {
					t.Fatalf("pending approvals for %s = %+v, want only %s %s", session, listed, toolName, args)
				}
				return listed[0].Approval
			}
			wait()
		}
	}
	local := submit(target, node.ID())
	first := awaitPending(local, target.ID, firstArgs)
	approved := commandFixture(t, node, protocol.Command{Kind: "resolve_approval", Data: protocol.CommandResolveApprovalPayload{
		Session: target.ID, Approval: first.ID, Decision: protocol.ConversationDecision{Kind: "approve"},
	}}).Data.(protocol.ConversationApproval)
	if approved.State != protocol.ConversationApprovalStateApproved || approved.Choice == nil || approved.Choice.Kind != "once" {
		t.Fatalf("ordinary approve changed behavior: %+v", approved)
	}
	pending := awaitPending(local, target.ID, secondArgs)
	peer := protocol.NodeID{42}
	trustedCallerFixture(t, node, peer) // A peer that shares the local user is still remote.
	remote := submit(other, peer)
	otherPending := awaitPending(local, other.ID, firstArgs)
	if again := awaitPending(local, target.ID, secondArgs); again.ID != pending.ID {
		t.Fatal("target lost its pending approval after the other session started")
	}
	deny := protocol.ConversationDecision{Kind: "deny"}
	internal := nodeModuleHost{node: node, moduleID: module.ID()}
	if got := awaitPending(invocation{ctx: ctx, host: internal}, target.ID, secondArgs); got.ID != pending.ID {
		t.Fatal("internal caller did not see the same pending approval")
	}
	t.Run("same session cannot deny", func(t *testing.T) {
		_, err := local.host.ResolveSessionApproval(local.ctx, target.ID, pending.ID, deny)
		requireModuleApprovalFault(t, err, protocol.ErrorCodePermissionDenied)
	})
	t.Run("remote caller cannot list or deny", func(t *testing.T) {
		_, err := remote.host.ListPendingSessionApprovals(remote.ctx, target.ID)
		requireModuleApprovalFault(t, err, protocol.ErrorCodePermissionDenied)
		_, err = remote.host.ResolveSessionApproval(remote.ctx, target.ID, pending.ID, deny)
		requireModuleApprovalFault(t, err, protocol.ErrorCodePermissionDenied)
		_, err = remote.host.ListPendingSessionApprovals(ctx, target.ID)
		requireModuleApprovalFault(t, err, protocol.ErrorCodePermissionDenied)
	})
	t.Run("only deny is allowed", func(t *testing.T) {
		for _, kind := range []string{"approve_always", "approve", "approve_session", "deny_with_reason"} {
			_, err := local.host.ResolveSessionApproval(local.ctx, other.ID, otherPending.ID, protocol.ConversationDecision{Kind: kind})
			requireModuleApprovalFault(t, err, protocol.ErrorCodeInvalidRequest)
		}
	})
	if got := awaitPending(local, target.ID, secondArgs); got.ID != pending.ID {
		t.Fatal("a rejected decision changed the pending approval")
	}
	if got := awaitPending(local, other.ID, firstArgs); got.ID != otherPending.ID {
		t.Fatal("a rejected decision changed the other pending approval")
	}
	_, err = internal.ResolveSessionApproval(ctx, other.ID, pending.ID, deny)
	requireModuleApprovalFault(t, err, protocol.ErrorCodeWrongTarget)

	denied, err := local.host.ResolveSessionApproval(local.ctx, other.ID, otherPending.ID, deny)
	if err != nil || denied.ID != otherPending.ID || denied.State != protocol.ConversationApprovalStateDenied {
		t.Fatalf("cross-session deny = %+v, %v", denied, err)
	}
	// The other turn requests its second approval only after waking from denial.
	// Only the new approval may appear in the list.
	if next := awaitPending(local, other.ID, secondArgs); next.ID == otherPending.ID {
		t.Fatal("turn did not advance after denial")
	}
	if executions.Load() != 1 {
		t.Fatalf("got %d tool executions, want only the ordinary approved call", executions.Load())
	}
}

func TestModuleSessionApprovalsWithoutAssembly(t *testing.T) {
	host := nodeModuleHost{node: &Node{}, moduleID: "unregistered"}
	_, err := host.ListPendingSessionApprovals(t.Context(), protocol.NewSessionID())
	requireModuleApprovalFault(t, err, protocol.ErrorCodePermissionDenied)
	_, err = host.ResolveSessionApproval(t.Context(), protocol.NewSessionID(), protocol.NewApprovalID(), protocol.ConversationDecision{Kind: "deny"})
	requireModuleApprovalFault(t, err, protocol.ErrorCodePermissionDenied)
}

func requireModuleApprovalFault(t *testing.T, err error, want protocol.ErrorCode) {
	t.Helper()
	fault, ok := errors.AsType[*protocol.Fault](err)
	if !ok || fault.Code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}
