package client

import (
	"context"
	"errors"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type smartCapabilityTransport struct {
	*clientTransport
	supported bool
	known     bool
}

func (t smartCapabilityTransport) PeerSmartApproval() (bool, bool) {
	return t.supported, t.known
}

func TestSmartPermissionSuppressesTransientApprovalNotice(t *testing.T) {
	t.Parallel()

	// Under PermissionSmart, transient ActivityWaitingApproval does not fire a
	// client-side approval toast (Smart pre-review may settle it immediately),
	// whereas ActivityWaitingInput still notifies and durable manual-fallback
	// warning notices from the Node still surface.
	smart := activitySession(1, protocol.ConversationStatusRunning)
	smart.Config.Permission = protocol.PermissionSmart
	smart.Activity.Title = "Smart session"
	smart.Activity.Run.Session = smart.ID

	var feed activityFeed
	feed.observe(protocol.Snapshot{Sessions: []protocol.Session{smart}})

	smart.Activity.Waiting = new(protocol.ActivityWaitingApproval)
	feed.observe(protocol.Snapshot{Sessions: []protocol.Session{smart}})
	if len(feed.notices) != 0 {
		t.Fatalf("PermissionSmart emitted transient approval notice: %+v", feed.notices)
	}

	// Questions (input) must still notify under PermissionSmart.
	smart.Activity.Waiting = new(protocol.ActivityWaitingInput)
	feed.observe(protocol.Snapshot{Sessions: []protocol.Session{smart}})
	if len(feed.notices) != 1 || feed.notices[0].Kind != "input" {
		t.Fatalf("PermissionSmart dropped input notice: %+v", feed.notices)
	}

	// Durable fallback warning notice from NotifyWaitingApproval must still surface.
	fallback := protocol.NotificationNotice{
		ID: protocol.NewNotificationID(), Sequence: 1, TimestampMs: 100,
		Content: protocol.NotificationDraft{
			Title:   smart.Activity.Title,
			Kind:    protocol.NotificationKindWarning,
			Session: &smart.ID,
			Details: &protocol.NotificationDetails{
				Kind: "task",
				Data: &protocol.NotificationDetailsTask{
					Turn: smart.Activity.Run.Turn, Status: protocol.ConversationStatusRunning,
				},
			},
		},
	}
	smart.Activity.Waiting = new(protocol.ActivityWaitingApproval)
	feed.observe(protocol.Snapshot{Sessions: []protocol.Session{smart}, Notifications: []protocol.NotificationNotice{fallback}})
	if len(feed.notices) != 2 || feed.notices[0].Kind != "approval" || feed.notices[1].Kind != "input" {
		t.Fatalf("PermissionSmart failed to surface durable manual fallback notice: %+v", feed.notices)
	}

	// PermissionAsk retains normal transient approval notices.
	ask := activitySession(2, protocol.ConversationStatusRunning)
	ask.Config.Permission = protocol.PermissionAsk
	ask.Activity.Run.Session = ask.ID
	var askFeed activityFeed
	askFeed.observe(protocol.Snapshot{Sessions: []protocol.Session{ask}})
	ask.Activity.Waiting = new(protocol.ActivityWaitingApproval)
	askFeed.observe(protocol.Snapshot{Sessions: []protocol.Session{ask}})
	if len(askFeed.notices) != 1 || askFeed.notices[0].Kind != "approval" {
		t.Fatalf("PermissionAsk lost transient approval notice: %+v", askFeed.notices)
	}
}

func TestClientSmartApprovalWireGuard(t *testing.T) {
	t.Parallel()

	if got := EffectivePermission(protocol.Permission("future_mode")); got != protocol.PermissionAsk {
		t.Fatalf("EffectivePermission(unknown) = %q, want %q", got, protocol.PermissionAsk)
	}
	if got := EffectivePermission(protocol.PermissionSmart); got != protocol.PermissionSmart {
		t.Fatalf("EffectivePermission(smart) = %q, want %q", got, protocol.PermissionSmart)
	}

	// Unsupported remote peer blocks PermissionSmart commands before touching transport.
	unsupportedBase := &clientTransport{}
	unsupported := New(smartCapabilityTransport{clientTransport: unsupportedBase, supported: false, known: true})
	t.Cleanup(func() { _ = unsupported.Close() })
	if unsupported.SupportsSmartApproval() {
		t.Fatal("SupportsSmartApproval() = true for unsupported peer")
	}

	smartPerm := protocol.PermissionSmart
	smartCfg := protocol.DefaultSessionConfig()
	smartCfg.Permission = protocol.PermissionSmart
	blockedCommands := []protocol.Command{
		{Kind: "set_session_config", Data: &protocol.CommandSetSessionConfigPayload{Session: protocol.NewSessionID(), Config: smartCfg}},
		{Kind: "create_session", Data: &protocol.CommandCreateSessionPayload{Config: &smartCfg}},
		{Kind: "start_project_task", Data: &protocol.StartProjectTaskInput{Permission: &smartPerm}},
		{Kind: "import_session", Data: &protocol.SessionImport{Config: smartCfg}},
	}
	for _, cmd := range blockedCommands {
		var fault *protocol.Fault
		if _, err := unsupported.Dispatch(context.Background(), protocol.NewRequest(unsupported.Target(), cmd)); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodeConflict {
			t.Fatalf("Dispatch(%s, smart) to unsupported peer = %v, want conflict", cmd.Kind, err)
		}
	}
	if len(unsupportedBase.requests) != 0 {
		t.Fatalf("blocked requests leaked to transport: %d", len(unsupportedBase.requests))
	}

	// Unknown enum is rejected even when peer supports Smart approval.
	supportedBase := &clientTransport{}
	supported := New(smartCapabilityTransport{clientTransport: supportedBase, supported: true, known: true})
	t.Cleanup(func() { _ = supported.Close() })
	if !supported.SupportsSmartApproval() {
		t.Fatal("SupportsSmartApproval() = false for supported peer")
	}

	unknownCfg := protocol.DefaultSessionConfig()
	unknownCfg.Permission = protocol.Permission("future_auto")
	var fault *protocol.Fault
	if _, err := supported.Dispatch(context.Background(), protocol.NewRequest(supported.Target(), protocol.Command{
		Kind: "set_session_config",
		Data: &protocol.CommandSetSessionConfigPayload{Session: protocol.NewSessionID(), Config: unknownCfg},
	})); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodeInvalidRequest {
		t.Fatalf("Dispatch(unknown permission) = %v, want invalid_request", err)
	}

	// Supported peer accepts PermissionSmart commands.
	if _, err := supported.Dispatch(context.Background(), protocol.NewRequest(supported.Target(), protocol.Command{
		Kind: "set_session_config",
		Data: &protocol.CommandSetSessionConfigPayload{Session: protocol.NewSessionID(), Config: smartCfg},
	})); err != nil {
		t.Fatalf("Dispatch(smart) to supported peer failed: %v", err)
	}
	if len(supportedBase.requests) != 1 {
		t.Fatalf("supported transport received %d requests, want 1", len(supportedBase.requests))
	}

	// Also verify connection-telemetry fallback when transport lacks PeerSmartApproval.
	connBase := &clientTransport{}
	connClient := New(connBase)
	t.Cleanup(func() { _ = connClient.Close() })
	p2p := link.RouteP2P
	connClient.mu.Lock()
	connClient.connection = link.ConnectionInfo{Route: &p2p, SmartApproval: false}
	connClient.mu.Unlock()
	fault = nil
	if _, err := connClient.Dispatch(context.Background(), protocol.NewRequest(connClient.Target(), protocol.Command{
		Kind: "set_session_config",
		Data: &protocol.CommandSetSessionConfigPayload{Session: protocol.NewSessionID(), Config: smartCfg},
	})); !errors.As(err, &fault) || fault.Code != protocol.ErrorCodeConflict {
		t.Fatalf("Dispatch(smart) on remote connection without SmartApproval = %v, want conflict", err)
	}
}
