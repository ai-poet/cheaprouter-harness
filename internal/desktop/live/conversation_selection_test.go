package live

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/panes"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preferences"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type selectionTestTransport struct {
	conversationTestTransport
	node *conversationTestSubscription
}

func (s *selectionTestTransport) Subscribe(ctx context.Context, topic protocol.Topic) (link.Subscription, error) {
	switch topic.Kind {
	case "node":
		return s.node, nil
	case "conversation":
		snapshot := protocol.DefaultConversationSnapshot()
		snapshot.Node, snapshot.Page.Session = s.Target(), topic.Data.(protocol.SessionID)
		stream := &conversationTestSubscription{updates: make(chan protocol.Update, 1), closed: make(chan struct{})}
		stream.updates <- protocol.Update{Kind: "conversation_snapshot", Data: snapshot}
		return stream, nil
	default:
		return s.conversationTestTransport.Subscribe(ctx, topic)
	}
}

func selectionSnapshot(titles ...string) protocol.Snapshot {
	snapshot := protocol.DefaultSnapshot()
	snapshot.Node = protocol.NodeID{1}
	for i, title := range titles {
		session := protocol.DefaultSession()
		session.ID, session.Revision, session.Activity.Title = protocol.SessionID{byte(i + 1)}, 1, title
		snapshot.Sessions = append(snapshot.Sessions, session)
	}
	return snapshot
}

type selectionTestWindow struct {
	r       *Runtime
	window  *ui.Tester
	source  *selectionTestTransport
	changes chan uint64
}

func selectionWindow(t *testing.T, snapshot protocol.Snapshot) selectionTestWindow {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	source := &selectionTestTransport{
		conversationTestTransport: conversationTestTransport{snapshot: snapshot},
		node:                      &conversationTestSubscription{updates: make(chan protocol.Update, 1), closed: make(chan struct{})},
	}
	source.node.updates <- protocol.Update{Kind: "snapshot", Data: snapshot}
	source.handle = func(request protocol.Request) (link.Response, bool) {
		if request.Command.Kind != "remove_session" {
			return link.Response{}, false
		}
		input := request.Command.Data.(protocol.CommandRemoveSessionPayload)
		return link.Response{Output: protocol.Output{Kind: "sessions_removed", Data: []protocol.SessionID{input.Session}}}, true
	}
	controller := client.New(source)
	t.Cleanup(func() { _ = controller.Close() })
	if err := controller.Start(ctx); err != nil {
		t.Fatal(err)
	}
	prefs := preferences.Open(filepath.Join(t.TempDir(), "desktop", "preferences.json"))
	prefs.Data.WelcomeSeen = new(true)
	r, err := NewWithPreferences(ctx, controller, prefs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	t.Cleanup(func() {
		r.workers.Wait()
		source.mu.Lock()
		defer source.mu.Unlock()
		for _, request := range source.requests {
			switch request.Command.Kind {
			case "create_session", "create_session_at", "start_session":
				t.Errorf("selecting a fallback started a Node session: %s", request.Command.Kind)
			}
		}
	})
	changes := make(chan uint64, 8)
	r.unsubscribe()
	r.unsubscribe = controller.OnChange(func() {
		r.changed()
		select {
		case changes <- controller.Snapshot().Cursor:
		default:
		}
	})
	window := ui.NewTesterWith(r.App.View, 1280, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true, ReduceTransparency: true}})
	window.SetLocale("en")
	window.Frame()
	return selectionTestWindow{r: r, window: window, source: source, changes: changes}
}

func (f selectionTestWindow) update(t *testing.T, cursor uint64, update protocol.Update) {
	t.Helper()
	f.source.node.updates <- update
	for {
		select {
		case got := <-f.changes:
			if got == cursor {
				f.window.Frame()
				return
			}
		case <-f.r.ctx.Done():
			t.Fatalf("Client did not apply %s at cursor %d: %v", update.Kind, cursor, f.r.controller.Err())
		}
	}
}

func (f selectionTestWindow) event(t *testing.T, kind string, data any) {
	t.Helper()
	cursor := f.r.controller.Snapshot().Cursor + 1
	f.update(t, cursor, protocol.Update{Kind: "event", Data: protocol.EventEnvelope{
		Node: f.source.Target(), Cursor: cursor, Event: protocol.Event{Kind: kind, Data: data},
	}})
}

func (f selectionTestWindow) composer(t *testing.T) ui.AccessInfo {
	t.Helper()
	field, ok := f.window.AccessByRole(ui.RoleTextField, i18n.In("en", "composer"))
	if !ok || field.Disabled || field.Bounds.W <= 0 || field.Bounds.H <= 0 {
		t.Fatalf("no usable composer on page %v: %q", f.r.App.Page, f.window.Texts())
	}
	return field
}

func TestSessionDeletionReturnsToDraft(t *testing.T) {
	snapshot := selectionSnapshot("Current chat", "Next chat", "Embedded assistant")
	first, second, assistant := snapshot.Sessions[0].ID, snapshot.Sessions[1].ID, snapshot.Sessions[2].ID
	snapshot.Sessions[2].Config.Assistant = &protocol.PluginConversationBinding{Package: protocol.PluginReference{Name: "fixture"}, ID: "assistant"}
	f := selectionWindow(t, snapshot)
	r, app := f.r, f.r.App
	for _, id := range []protocol.SessionID{first, second} {
		r.OpenSession(id.String())
		f.window.Frame()
		cv := app.Data.Find(id.String())
		if cv == nil || app.FocusedConversation() != cv.ID {
			t.Fatalf("session %s did not open: %s", id, app.FocusedConversation())
		}
		drafts := r.drafts
		r.removeSession(cv)
		r.workers.Wait()
		f.window.Frame()
		if app.FocusedConversation() != cv.ID || r.drafts != drafts {
			t.Fatal("delete acknowledgement changed the view before the Client observed removal")
		}
		f.event(t, "sessions_removed", []protocol.SessionID{id})
		if draft := app.Data.Find(app.FocusedConversation()); app.Data.Find(id.String()) != nil || draft == nil || !unsentDraft(draft) || draft.Node != snapshot.Node.String() {
			t.Fatalf("removing %s did not open a draft on %s", id, snapshot.Node)
		}
	}
	f.source.mu.Lock()
	var removals []protocol.CommandRemoveSessionPayload
	for _, request := range f.source.requests {
		if request.Command.Kind == "remove_session" {
			removals = append(removals, request.Command.Data.(protocol.CommandRemoveSessionPayload))
		}
	}
	f.source.mu.Unlock()
	if !slices.Equal(removals, []protocol.CommandRemoveSessionPayload{{Session: first, ExpectedRevision: 1}, {Session: second, ExpectedRevision: 1}}) {
		t.Fatalf("Desktop did not send the expected removals: %+v", removals)
	}
	draft, drafts := app.FocusedConversation(), r.drafts
	if cv := app.Data.Find(draft); cv == nil || !unsentDraft(cv) || len(app.Sidebar.Order()) != 0 || app.Data.Find(assistant.String()) == nil {
		t.Fatalf("selected %q instead of a draft with only the embedded assistant left", draft)
	}
	field := f.composer(t)
	f.window.ClickAt(field.Bounds.X+field.Bounds.W/2, field.Bounds.Y+field.Bounds.H/2)
	f.window.Type("Local input")
	f.window.Frame()
	if got := app.Composer(draft).Draft; got != "Local input" {
		t.Fatalf("typing did not reach the fallback composer: %q", got)
	}
	f.event(t, "cursor", nil)
	if got := app.Composer(draft).Draft; app.FocusedConversation() != draft || got != "Local input" || r.drafts != drafts {
		t.Fatalf("unrelated update changed the local draft %q: input %q, drafts %d", draft, got, r.drafts)
	}
}

func TestEmptySessionSnapshotReusesDraft(t *testing.T) {
	for _, test := range []struct {
		name string
		page shell.Page
	}{{"conversation", shell.ConversationPage}, {"independent resource", shell.GitPage}} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := selectionSnapshot("Prior chat")
			project := protocol.Project{ID: protocol.ProjectID{1}, Name: "Independent project"}
			snapshot.Projects = []protocol.Project{project}
			f := selectionWindow(t, snapshot)
			r, app := f.r, f.r.App
			r.newDraft(nil)
			draft := app.Sidebar.Selected
			composer := app.Composer(draft)
			composer.Draft = "Keep this draft"
			r.OpenSession(snapshot.Sessions[0].ID.String())
			f.window.Frame()
			if test.page == shell.GitPage {
				app.Navigate(test.page)
				f.window.Frame()
			}
			snapshot.Cursor++
			snapshot.Sessions = nil
			f.update(t, snapshot.Cursor, protocol.Update{Kind: "snapshot", Data: snapshot})
			if len(r.controller.Snapshot().Sessions) != 0 || app.Page != test.page || r.drafts != 1 {
				t.Fatalf("empty snapshot changed page %v to %v or replaced the draft: %d drafts", test.page, app.Page, r.drafts)
			}
			if test.page == shell.GitPage {
				if app.Sidebar.Selected == draft {
					t.Fatal("empty snapshot selected the background draft")
				}
				app.Navigate(shell.ConversationPage)
				f.window.Frame()
			}
			if app.FocusedConversation() != draft || app.Composer(draft) != composer || f.composer(t).Value != "Keep this draft" {
				t.Fatalf("the conversation page did not restore editable draft %q: selected %q", draft, app.FocusedConversation())
			}
		})
	}
}

func selectionSplit(targets ...panes.Target) *panes.Node {
	group := &panes.Node{Axis: panes.Row}
	for _, t := range targets {
		group.Children = append(group.Children, &panes.Node{Target: t})
		group.Sizes = append(group.Sizes, 1)
	}
	return group
}

func TestSessionDeletionKeepsSurvivingSplit(t *testing.T) {
	f := selectionWindow(t, selectionSnapshot("One", "Two", "Three", "Four", "Five"))
	r, app := f.r, f.r.App
	ids := app.Sidebar.Order()
	session := func(i int) panes.Target { return panes.Target{Kind: panes.Session, ID: ids[i]} }
	current, background, sibling := session(1), session(2), session(4)
	other := selectionSplit(session(0), session(3))
	other.Sizes = []float32{0.375, 0.625}
	prefs := app.Prefs()
	prefs.Panes = []*panes.Node{selectionSplit(current, background, sibling), other}
	app.SetPrefs(prefs)
	r.OpenSession(current.ID)
	app.Composer(sibling.ID).Draft = "Split input"
	f.window.Frame()

	backgroundID, _ := protocol.ParseSessionID(background.ID)
	f.event(t, "sessions_removed", []protocol.SessionID{backgroundID})
	if groups := app.Prefs().Panes; app.FocusedConversation() != current.ID || len(groups) != 2 || !slices.Equal(groups[0].Targets(), []panes.Target{current, sibling}) {
		t.Fatalf("removing a background pane changed the focused split: %q, %v", app.FocusedConversation(), groups)
	}
	currentID, _ := protocol.ParseSessionID(current.ID)
	f.event(t, "sessions_removed", []protocol.SessionID{currentID})
	groups := app.Prefs().Panes
	if app.FocusedConversation() != sibling.ID || len(groups) != 1 || r.drafts != 0 ||
		!slices.Equal(groups[0].Targets(), []panes.Target{session(0), session(3)}) || !slices.Equal(groups[0].Sizes, []float32{0.375, 0.625}) {
		t.Fatalf("removing the focused pane chose %q or changed unrelated splits: %v", app.FocusedConversation(), groups)
	}
	if got := f.composer(t).Value; got != "Split input" {
		t.Fatalf("surviving pane lost its composer: %q", got)
	}
}

func TestSessionDeletionKeepsWorkspaceTerminal(t *testing.T) {
	snapshot := selectionSnapshot("Split chat", "Other chat")
	inside, outside := snapshot.Sessions[0].ID, snapshot.Sessions[1].ID
	terminal := protocol.TerminalID{1}
	snapshot.Terminals = []protocol.TerminalInfo{{ID: terminal, Status: protocol.TerminalStatus{Kind: "running"}}}
	f := selectionWindow(t, snapshot)
	r, app := f.r, f.r.App
	const screen = "Independent terminal screen"
	app.Panel.TerminalActions.Pane = func(c *ui.Context, _ string) { ui.Text(c, screen) }
	prefs := app.Prefs()
	prefs.WorkspaceTerminals = []shell.WorkspaceTerminal{{ID: terminal.String(), Title: "Workspace shell"}}
	prefs.Panes = []*panes.Node{selectionSplit(panes.Target{Kind: panes.Session, ID: inside.String()}, panes.Target{Kind: panes.Terminal, ID: terminal.String()})}
	app.SetPrefs(prefs)
	r.OpenSession(outside.String())
	app.OpenWorkspaceTerminal(terminal.String(), "Workspace shell")
	f.window.Frame()
	f.event(t, "sessions_removed", []protocol.SessionID{outside})
	if app.FocusedConversation() != "" || !f.window.HasText(screen) || r.drafts != 0 {
		t.Fatal("deleting a session in the background displaced the focused terminal")
	}
	r.OpenSession(inside.String())
	f.window.Frame()
	f.event(t, "sessions_removed", []protocol.SessionID{inside})
	if app.FocusedConversation() != "" || !f.window.HasText(screen) || r.drafts != 0 {
		t.Fatal("deleting the last session displaced a surviving split terminal")
	}
	app.DropWorkspaceTerminal(terminal.String())
	f.window.Frame()
	if cv := app.Data.Find(app.FocusedConversation()); cv == nil || !unsentDraft(cv) {
		t.Fatal("leaving the terminal did not recover the empty conversation view")
	}
	f.composer(t)
}

func TestOpenConversationRestoresDraftOnRequestedNode(t *testing.T) {
	snapshot := selectionSnapshot("Local chat")
	f := selectionWindow(t, snapshot)
	r, app := f.r, f.r.App
	local := snapshot.Node.String()
	existing := snapshot.Sessions[0].ID.String()
	remote := (protocol.NodeID{9}).String()
	app.OpenConversationOn(local, "")
	localDraft := app.FocusedConversation()
	app.Composer(localDraft).Draft = "Local input"

	// The ID is valid, but it belongs to another Node.
	r.OpenSessionOn(remote, existing)
	f.window.Frame()
	remoteDraft := app.FocusedConversation()
	if cv := app.Data.Find(remoteDraft); cv == nil || !unsentDraft(cv) || cv.Node != remote || app.Composer(cv.ID).Host != remote {
		t.Fatalf("wrong-node session selected %q instead of a draft on %s", remoteDraft, remote)
	}
	field := f.composer(t)
	f.window.ClickAt(field.Bounds.X+field.Bounds.W/2, field.Bounds.Y+field.Bounds.H/2)
	f.window.Type("Remote input")
	f.window.Frame()
	if !app.OpenConversationOn(local, existing) {
		t.Fatal("could not open the existing session on its Node")
	}
	f.window.Frame()
	for _, id := range []string{(protocol.SessionID{8}).String(), (protocol.SessionID{}).String(), ""} {
		if app.OpenConversationOn(remote, id) {
			t.Fatalf("opened missing session %q", id)
		}
		f.window.Frame()
		if app.FocusedConversation() != remoteDraft || f.composer(t).Value != "Remote input" {
			t.Fatalf("opening %q lost the requested Node's draft", id)
		}
	}
	app.OpenConversationOn(local, "")
	f.window.Frame()
	if app.FocusedConversation() != localDraft || f.composer(t).Value != "Local input" {
		t.Fatal("the remote fallback displaced the existing local draft")
	}

	missing := protocol.SessionID{8}.String()
	app.OpenConversationOn(local, existing)
	r.enqueue(func(c *ui.Context) {
		if !r.openChatLink(c, existing, "sailry://session/"+missing) {
			t.Error("the stale session link was not handled")
		}
	})
	f.window.Frame()
	if app.FocusedConversation() != localDraft || f.composer(t).Value != "Local input" {
		t.Fatal("the stale link did not restore the draft on its source Node")
	}

	app.Data.Notices = append(app.Data.Notices, &viewmodel.Notice{ID: "old-notice", Node: remote, Session: missing})
	r.OpenNotice("old-notice")
	f.window.Frame()
	if app.FocusedConversation() != remoteDraft || f.composer(t).Value != "Remote input" {
		t.Fatal("the stale notification did not restore the draft on its recorded Node")
	}
}

func TestOpenSessionYieldsToEditedFallbackDraft(t *testing.T) {
	for _, edited := range []bool{false, true} {
		name := "untouched"
		if edited {
			name = "edited"
		}
		t.Run(name, func(t *testing.T) {
			full := selectionSnapshot("Existing chat", "Late chat")
			initial := full
			initial.Sessions = full.Sessions[:1:1]
			f := selectionWindow(t, initial)
			r, app := f.r, f.r.App
			target := full.Sessions[1].ID.String()
			r.OpenSessionOn(full.Node.String(), target)
			f.window.Frame()
			draft := app.FocusedConversation()
			if cv := app.Data.Find(draft); cv == nil || !unsentDraft(cv) {
				t.Fatal("opening an unprojected session did not immediately open an editable draft")
			}
			f.composer(t)
			want := target
			if edited {
				app.Composer(draft).Draft = "Keep working here"
				want = draft
			}
			full.Cursor = r.controller.Snapshot().Cursor + 1
			f.update(t, full.Cursor, protocol.Update{Kind: "snapshot", Data: full})
			if got := app.FocusedConversation(); got != want {
				t.Fatalf("late projection focused %q, want %q", got, want)
			}
		})
	}
}
