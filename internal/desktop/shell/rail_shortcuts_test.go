package shell

import (
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/egoist/mygo/ui"
)

func TestRailHintDelayAndRelease(t *testing.T) {
	a, tt := newTester(t)
	tt.HoldModifiers(ui.Cmd)
	tt.Frame()
	tt.Advance(499 * time.Millisecond)
	tt.Frame()
	if a.railHint(0) != "" || a.Sidebar.NewChatHint != "" {
		t.Fatal("hints appeared before the hold delay")
	}
	tt.Advance(time.Millisecond)
	tt.Frame()
	if r, ok := tt.Find("1"); !ok || r.X >= RailWidth || a.Sidebar.NewChatHint != "N" {
		t.Fatalf("missing hints at 500ms: %v, %q, %q", r, a.railHints, a.Sidebar.NewChatHint)
	}
	if _, ok := tt.Find("N"); !ok {
		t.Fatal("no shortcut on the New chat button")
	}
	tt.HoldModifiers(0)
	tt.Frame()
	if a.railHint(0) != "" || a.Sidebar.NewChatHint != "" {
		t.Fatal("hints remained on release")
	}
	tt.HoldModifiers(ui.Cmd)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	tt.SetWindowActive(false)
	tt.Frame()
	if a.railHint(0) != "" || a.Sidebar.NewChatHint != "" {
		t.Fatal("hints remained after deactivation")
	}
}

func TestRailPositionsAndOverrides(t *testing.T) {
	a, tt := newTester(t)
	a.features = []string{"unavailable", "page:git", "page:files"}
	a.unpinned = map[string]bool{"page:git": true}
	a.Page = ConversationPage
	tt.Frame()
	tt.Key(ui.Cmd, ui.Key1)
	tt.Frame()
	if a.Page != FilesPage {
		t.Fatalf("unavailable or unpinned pages consumed a position: %v", a.Page)
	}
	a.unpinned["page:git"] = false
	tt.Frame()
	tt.Key(ui.Cmd, ui.Key1)
	tt.Frame()
	if a.Page != GitPage {
		t.Fatalf("position did not follow pinning: %v", a.Page)
	}
	tt.Key(ui.Cmd, ui.Key3)
	tt.Frame()
	if !a.more {
		t.Fatal("More did not take the next position")
	}
	a.more = false
	a.Settings.Keys.Record("conversation.new")
	a.Settings.Keys.Take(settings.Chord{Mods: ui.Cmd, Key: ui.Key2})
	tt.HoldModifiers(0)
	tt.Frame()
	tt.HoldModifiers(ui.Cmd)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if a.railHint(1) != "" || a.railHint(2) != "3" || a.Sidebar.NewChatHint != "2" {
		t.Fatalf("rebound new chat conflicts with the rail: %q %q", a.railHints, a.Sidebar.NewChatHint)
	}
}

func TestPanelToggleShortcutHint(t *testing.T) {
	a, tt := newTester(t)
	a.Settings.Keys.Record("panel.toggle")
	a.Settings.Keys.Take(settings.Chord{Mods: ui.Cmd, Key: ui.KeyJ})
	tt.HoldModifiers(ui.Cmd)
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	if a.panelHint != "J" {
		t.Fatalf("panel hint did not follow rebound key: %q", a.panelHint)
	}
	before := a.PanelOpen
	tt.Key(ui.Cmd, ui.KeyJ)
	tt.Frame()
	if a.PanelOpen == before {
		t.Fatal("rebound panel toggle key did not toggle the panel")
	}
	a.Settings.Keys.Record("panel.toggle")
	a.Settings.Keys.Clear()
	a.Settings.Keys.Cancel()
	tt.HoldModifiers(0)
	tt.Frame()
	tt.HoldModifiers(ui.Cmd)
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	if a.panelHint != "" {
		t.Fatalf("disabled shortcut retained a hint: %q", a.panelHint)
	}
}

func TestRailSkipsSystemShortcutDigit(t *testing.T) {
	a, tt := newTester(t)
	a.Settings.Keys.Record("system.activate")
	a.Settings.Keys.Take(settings.Chord{Mods: ui.Cmd, Key: ui.Key1})
	tt.HoldModifiers(ui.Cmd)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if a.railHint(0) != "" || a.railHints[1] != "2" {
		t.Fatalf("system shortcut digit was not reserved: %q", a.railHints)
	}
}
