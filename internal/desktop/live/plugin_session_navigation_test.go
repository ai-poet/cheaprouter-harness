package live

import (
	"strings"
	"testing"

	desktopplugins "github.com/ai-poet/cheaprouter-harness/internal/desktop/plugins"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestPluginOpenSessionRetainsExecutionNode(t *testing.T) {
	local, remote := protocol.DefaultSnapshot(), protocol.DefaultSnapshot()
	local.Node, remote.Node = protocol.NodeID{1}, protocol.NodeID{2}
	localSession, remoteSession := protocol.DefaultSession(), protocol.DefaultSession()
	localSession.ID, remoteSession.ID = protocol.NewSessionID(), protocol.NewSessionID()
	local.Sessions, remote.Sessions = []protocol.Session{localSession}, []protocol.Session{remoteSession}
	root := pluginViewFixture(t, &pluginViewTestNode{snapshot: local})
	root.App.Hooks.OpenDraftOn = root.openDraftForSession
	bound := root.newBinding(ownershipClient(t, remote))
	t.Cleanup(func() { _ = bound.Close() })
	root.bindings = map[string]*Runtime{remote.Node.String(): bound}
	info := protocol.DefaultPluginInfo()
	info.Summary.Name, info.Summary.Digest, info.Summary.Enabled = "navigation-fixture", strings.Repeat("a", 64), true
	root.packages.infos[info.Summary.Name] = info
	scope := protocol.DefaultPluginContext()
	scope.Package = packageReference(info.Summary)
	native := desktopplugins.NewNativeBinding(t.Context())
	state := pluginNativeState{runtime: root, scope: scope, native: &native}

	state.openSession(remoteSession.ID, &remote.Node)
	if root.App.Sidebar.Selected != remoteSession.ID.String() {
		t.Fatal("scheduled session did not open on its captured execution Node")
	}
	unknown := protocol.NodeID{3}
	for _, node := range []protocol.NodeID{unknown, remote.Node} {
		state.openSession(localSession.ID, &node)
		draft := root.App.Sidebar.Selected
		if cv := root.App.Data.Find(draft); cv == nil || !unsentDraft(cv) || cv.Node != node.String() {
			t.Fatalf("missing session on %s did not open that Node's draft", node)
		}
		comp := root.App.Composer(draft)
		comp.Draft = "Retain this prompt"
		state.openSession(protocol.SessionID{}, &node)
		if root.App.Sidebar.Selected != draft || comp.Draft != "Retain this prompt" {
			t.Fatalf("opening a zero session on %s displaced its draft", node)
		}
	}
	state.openSession(localSession.ID)
	if root.App.Sidebar.Selected != localSession.ID.String() {
		t.Fatal("omitted execution Node did not retain the view's existing host")
	}
}
