package shell

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
)

func TestWorkspaceConversationHostActionUsesCapturedNode(t *testing.T) {
	local := &viewmodel.Conversation{Node: "local", ID: "local-session"}
	remote := &viewmodel.Conversation{Node: "remote", ID: "remote-session"}
	a := NewLive(&viewmodel.Data{Unassigned: []*viewmodel.Conversation{local, remote}, Workspace: &viewmodel.Workspace{}})
	a.OpenConversationOn(remote.Node, remote.ID)
	a.OpenWorkspaceTerminal("terminal", "Workspace terminal")

	a.Host = remote.Node
	open := a.hostActions().OpenSession
	a.Host = local.Node
	// An explicit open must switch to the session even when its ID was already
	// the sidebar selection behind the active terminal.
	open(remote.ID)
	if a.FocusedConversation() != remote.ID || a.ActiveTerminal() != "" {
		t.Fatal("the host action did not switch the active workspace to its session")
	}

	var fallbackNode string
	a.Hooks.OpenDraftOn = func(node, _ string) { fallbackNode = node }
	open(local.ID)
	if fallbackNode != remote.Node || a.FocusedConversation() == local.ID {
		t.Fatal("the host action lost its captured Node or opened a session on the wrong Node")
	}
}
