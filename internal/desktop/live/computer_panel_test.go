package live

import (
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/panel"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preferences"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/node/computer"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestComputerPanelLifecycleAndAutoOpen(t *testing.T) {
	snapshot := protocol.DefaultSnapshot()
	snapshot.Node = protocol.NodeID{1}
	session := protocol.DefaultSession()
	session.ID = protocol.SessionID{2}
	session.Revision = 1
	snapshot.Sessions = []protocol.Session{session}
	snapshot.Plugins = []protocol.PluginSummary{{
		Name:          "computer",
		Enabled:       true,
		Compatibility: protocol.PluginCompatibility{Kind: "compatible"},
	}}

	controller := client.New(&conversationTestTransport{snapshot: snapshot})
	if err := controller.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer controller.Close()

	r, err := NewWithPreferences(t.Context(), controller, preferences.Open(t.TempDir()+"/preferences.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	if r.App.Panel.ComputerActions == nil {
		t.Fatal("expected ComputerActions to be bound during NewWithPreferences")
	}

	var screen computer.Screen
	var mirror computer.Mirror
	inv := func() (computer.Invocation, error) {
		return computer.Invocation{Command: "fake-agent-desktop"}, nil
	}
	r.SetComputerLocal(&screen, &mirror, inv)
	r.computerPanel.mu.Lock()
	r.computerPanel.runOnMain = func(fn func()) { fn() }
	r.computerPanel.windows = []computer.WindowInfo{{
		ID:     "w-1",
		App:    "Safari",
		Title:  "Docs",
		Bounds: computer.WindowBounds{X: 0, Y: 0, Width: 800, Height: 600},
	}}
	r.computerPanel.mu.Unlock()

	r.App.Page = shell.ConversationPage
	r.App.Sidebar.Selected = session.ID.String()

	// Recording active computer-use activity should enqueue auto-opening the Computer panel.
	tok := mirror.BeginActivity(computer.Activity{
		SessionID: session.ID.String(),
		TurnID:    "turn-1",
		Tool:      "desktop_click",
		App:       "Safari",
		WindowID:  "w-1",
		Mutating:  true,
	})
	tt := ui.NewTester(func(c *ui.Context) { r.drain(c) }, 800, 600)
	tt.Frame()

	if !r.App.PanelOpen || r.App.Panel.Active.Kind != panel.Computer {
		t.Fatalf("expected active computer tool to auto-open Computer panel: open=%v active=%+v", r.App.PanelOpen, r.App.Panel.Active)
	}

	snap := r.App.Panel.ComputerActions.State()
	if !snap.Local || !snap.Available || !snap.Enabled || !snap.AIActive || snap.SelectedWindowID != "w-1" || snap.SelectedApp != "Safari" {
		t.Fatalf("unexpected ComputerSnapshot: %+v", snap)
	}

	// Pause toggles the underlying computer.Screen gate and propagates back to the snapshot.
	r.App.Panel.ComputerActions.TogglePause()
	if !screen.Paused() || !r.App.Panel.ComputerActions.State().AIPaused {
		t.Fatal("TogglePause did not pause computer.Screen and reflect in snapshot")
	}
	r.App.Panel.ComputerActions.TogglePause()
	if screen.Paused() || r.App.Panel.ComputerActions.State().AIPaused {
		t.Fatal("second TogglePause did not resume computer.Screen")
	}

	mirror.EndActivity(tok, "Safari", "w-1")
	if r.App.Panel.ComputerActions.State().AIActive {
		t.Fatal("EndActivity did not clear AIActive in ComputerSnapshot")
	}

	// OpenSettings routes to Permissions when Screen Recording permission is missing,
	// and to Plugins when the computer plugin is disabled.
	r.permissions.cards = []permissionCard{{
		subject: "dev.sailry.computer",
		kind:    protocol.PermissionsKindScreenRecording,
		status:  "permission_required",
	}}
	if !r.App.Panel.ComputerActions.State().NeedsScreenPermission {
		t.Fatal("expected NeedsScreenPermission=true when Screen Recording is required")
	}
	r.App.Panel.ComputerActions.OpenSettings()
	if r.App.Page != shell.SettingsPage || r.App.Settings.Section != settings.Permissions {
		t.Fatalf("OpenSettings with missing permission went to page=%v section=%v", r.App.Page, r.App.Settings.Section)
	}

	// Prevent lingering poll timer callbacks from firing after test teardown.
	r.computerPanelSetVisible(false)
	time.Sleep(5 * time.Millisecond)
}
