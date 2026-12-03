package live

import (
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func verifiedDirectoryFixture(a *protocol.ConversationAssociation) *protocol.ConversationAssociation {
	a.Directory, a.RequestedDirectory = a.RequestedDirectory, ""
	return a
}

func TestDirectoryNavigationUsesNewestActiveVerifiedSessionOnItsNode(t *testing.T) {
	local := selectionSnapshot("Old active", "New active", "Archived history", "Unverified chat", "Ordinary chat", "Team discussion")
	bot, team := protocol.RoleID{1}, protocol.TeamID{1}
	local.Roles = []protocol.RoleProfile{{ID: bot, Name: "Directory Bot"}}
	local.Teams = []protocol.TeamProfile{{ID: team, Name: "Directory Team"}}
	for i := range local.Sessions {
		local.Sessions[i].CreationOrder = uint64(i + 1)
	}
	for i := range 3 {
		local.Sessions[i].Association = verifiedDirectoryFixture(protocol.NewBotDiscussion(bot))
	}
	lastActivity := int64(100)
	local.Sessions[0].Activity.Run = &protocol.ConversationRun{FinishedMs: &lastActivity}
	local.Sessions[2].Archived = true
	local.Sessions[3].Association = protocol.NewBotDiscussion(bot)
	local.Sessions[5].Association = verifiedDirectoryFixture(protocol.NewTeamDiscussion(team))

	f := selectionWindow(t, local)
	r, app := f.r, f.r.App
	remote := selectionSnapshot("Other Node Bot discussion")
	remote.Node = protocol.NodeID{8}
	remote.Sessions[0].ID = protocol.SessionID{8}
	remote.Roles = local.Roles
	remote.Sessions[0].Association = verifiedDirectoryFixture(protocol.NewBotDiscussion(bot))
	remote.Sessions[0].CreationOrder = 999
	bound := r.newBinding(ownershipClient(t, remote))
	t.Cleanup(func() { _ = bound.Close() })
	r.bindings = map[string]*Runtime{remote.Node.String(): bound}
	r.project()

	for _, tc := range []struct {
		node protocol.NodeID
		kind string
		want protocol.SessionID
	}{
		{local.Node, protocol.DirectoryBot, local.Sessions[1].ID},
		{remote.Node, protocol.DirectoryBot, remote.Sessions[0].ID},
		{local.Node, protocol.DirectoryTeam, local.Sessions[5].ID},
	} {
		i := slices.IndexFunc(app.Data.Directory, func(contact viewmodel.DirectoryContact) bool {
			return contact.Node == tc.node.String() && contact.Kind == tc.kind
		})
		if i < 0 {
			t.Fatalf("missing standing %s entry on %s", tc.kind, tc.node)
		}
		app.Sidebar.Actions.OpenDirectory(app.Data.Directory[i], false)
		if got := app.FocusedConversation(); got != tc.want.String() {
			t.Fatalf("open %s on %s: got %s, want %s", tc.kind, tc.node, got, tc.want)
		}
	}
	listed := app.Sidebar.Order()
	for _, i := range []int{0, 1, 2, 5} {
		id := local.Sessions[i].ID.String()
		if app.Data.Find(id) == nil || slices.Contains(listed, id) {
			t.Fatalf("discussion %s is not retained solely for explicit navigation", id)
		}
	}
	for _, i := range []int{3, 4} {
		if !slices.Contains(listed, local.Sessions[i].ID.String()) {
			t.Fatalf("ordinary chat %d disappeared", i)
		}
	}
	archived := local.Sessions[2].ID.String()
	if !app.OpenConversationOn(local.Node.String(), archived) || !(&conversationActions{r: r, cv: app.Data.Find(archived)}).readonly() {
		t.Fatal("explicitly opened archived discussion should be read-only")
	}
}

func TestDirectoryDraftKeepsContactTextAndRequestsFreshCreation(t *testing.T) {
	snapshot := selectionSnapshot("Existing discussion")
	bot := protocol.NewRoleID()
	snapshot.Roles = []protocol.RoleProfile{{ID: bot, Name: "Directory Bot"}}
	session := snapshot.Sessions[0].ID.String()
	snapshot.Sessions[0].Association = verifiedDirectoryFixture(protocol.NewBotDiscussion(bot))

	f := selectionWindow(t, snapshot)
	r, app := f.r, f.r.App
	node := snapshot.Node.String()
	contact := app.Data.Directory[0]
	f.event(t, "sessions_removed", []protocol.SessionID{snapshot.Sessions[0].ID})
	app.Sidebar.Actions.OpenDirectory(contact, false)
	id := app.FocusedConversation()
	cv, comp := app.Data.Find(id), app.Composer(id)
	if cv == nil || !unsentDraft(cv) || !cv.Directory.Matches(&contact) || comp.Host != node {
		t.Fatalf("no contact draft on its Node: %+v", cv)
	}
	checkCommand := func(reuse bool) {
		t.Helper()
		cmd, err := r.draftCreationCommand(cv, comp, composer.Message{})
		input, ok := cmd.Data.(protocol.CommandCreateSessionPayload)
		if err != nil || cmd.Kind != "create_session" || !ok || input.ReuseExisting != reuse || input.Config != nil ||
			input.Association == nil || input.Association.Bot == nil || *input.Association.Bot != bot || input.Association.IsDirectoryDiscussion() {
			t.Fatalf("incorrect draft request (reuse=%v): %+v, %v", reuse, cmd, err)
		}
	}
	checkCommand(true)
	comp.Draft = "Keep this contact prompt"
	app.Sidebar.Actions.OpenDirectory(contact, true)
	checkCommand(false)
	if app.FocusedConversation() != id || comp.Draft != "Keep this contact prompt" {
		t.Fatal("New chat lost the existing contact input")
	}

	remote := protocol.NodeID{9}.String()
	if app.OpenConversationOn(remote, session) {
		t.Fatal("opened a discussion on the wrong Node")
	}
	wrong := app.Data.Find(app.FocusedConversation())
	if wrong == nil || !unsentDraft(wrong) || wrong.Node != remote || wrong.Directory != nil {
		t.Fatalf("wrong Node received another Node's contact: %+v", wrong)
	}
	app.Data.Notices = append(app.Data.Notices, &viewmodel.Notice{ID: "notice", Node: node, Session: session})
	r.OpenNotice("notice")
	if app.FocusedConversation() != id || comp.Draft != "Keep this contact prompt" {
		t.Fatal("stale notification did not restore the contact draft")
	}
	r.enqueue(func(c *ui.Context) {
		if !r.openChatLink(c, id, "sailry://session/"+session) {
			t.Error("stale discussion link was not routed")
		}
	})
	f.window.Frame()
	if app.FocusedConversation() != id || comp.Draft != "Keep this contact prompt" {
		t.Fatal("stale link did not restore the contact draft")
	}
}
