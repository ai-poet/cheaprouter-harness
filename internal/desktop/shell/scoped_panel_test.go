package shell

import (
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/panel"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
)

func TestScopedPanelRejectsAnotherConversationAndPage(t *testing.T) {
	first := &viewmodel.Conversation{ID: "first", Node: "node-a"}
	second := &viewmodel.Conversation{ID: "second", Node: "node-b"}
	app := NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}, Unassigned: []*viewmodel.Conversation{first, second}})
	if !app.OpenConversationOn(first.Node, first.ID) {
		t.Fatal("first conversation did not open")
	}
	app.MountPanel()
	child := panel.Tab{Kind: panel.Subagent, ID: "child"}
	app.Panel.Show(child)
	host := app.CaptureConversationPanel(first.ID, child)
	if host == (PanelHost{}) || app.CaptureConversationPanel(second.ID, child) != (PanelHost{}) {
		t.Fatal("child did not capture only its containing panel")
	}
	resource := panel.Tab{Kind: panel.Artifact, ID: "source"}
	show := func(p *panel.State) { p.Show(resource) }
	if !app.OpenScopedPanel(host, show) || !app.PanelOwnsTab(host, resource) {
		t.Fatal("resource was not opened in its captured host")
	}

	app.OpenConversationOn(second.Node, second.ID)
	app.MountPanel()
	other := panel.Tab{Kind: panel.Browser, ID: "unrelated"}
	app.Panel.Show(other)
	if app.OpenScopedPanel(host, show) || !app.PanelOwnsTab(host, resource) || !slices.Equal(app.Panel.Tabs, []panel.Tab{other}) {
		t.Fatalf("stale host changed the selected panel: %v", app.Panel.Tabs)
	}
	app.OpenConversationOn(first.Node, first.ID)
	app.MountPanel()
	app.Navigate(PluginPage)
	if app.OpenScopedPanel(host, show) || app.Page != PluginPage {
		t.Fatal("a plugin page borrowed the selected conversation's strip")
	}
	app.Navigate(ConversationPage)
	first.Node = "replacement"
	if app.OpenScopedPanel(host, show) {
		t.Fatal("the old Node's captured panel was used after replacement")
	}
}
