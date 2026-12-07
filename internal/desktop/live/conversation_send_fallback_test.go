package live

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preferences"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestComposerGuidanceDecision(t *testing.T) {
	active := protocol.ConversationRun{Turn: protocol.TurnID{1}, Kind: "task", Status: "running"}
	for _, tc := range []struct {
		name, reference string
		run             protocol.ConversationRun
		waiting         bool
		guide, queue    bool
	}{
		{name: "idle with recipient", reference: "agent", run: protocol.ConversationRun{Status: "completed"}},
		{name: "running task", run: active, guide: true},
		{name: "file is not a recipient", reference: "file", run: active, guide: true},
		{name: "agent recipient", reference: "agent", run: active, queue: true},
		{name: "team recipient", reference: "team", run: active, queue: true},
		{name: "stopping task", run: protocol.ConversationRun{Kind: "task", Status: "stopping"}, queue: true},
		{name: "manual compaction", run: protocol.ConversationRun{Kind: "compaction", Status: "running"}, queue: true},
		{name: "queued run", run: protocol.ConversationRun{Kind: "task", Status: "queued"}, queue: true},
		{name: "queue without active run", waiting: true, queue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := protocol.ConversationPage{Runs: []protocol.ConversationRun{tc.run}}
			if tc.waiting {
				page.Queue.Items = []protocol.ConversationPending{{Turn: protocol.TurnID{2}}}
			}
			input := protocol.ConversationInput{}
			if tc.reference != "" {
				input.References = []protocol.ConversationReference{{Target: protocol.ConversationReferenceTarget{Kind: tc.reference}}}
			}
			var want protocol.TurnID
			if tc.guide {
				want = active.Turn
			}
			if recipient, queue := composerGuidance(page, input); recipient != want || queue != tc.queue {
				t.Fatalf("route = (%v, %v), want (%v, %v)", recipient, queue, want, tc.queue)
			}
		})
	}
}

func TestComposerThinkingSendFallback(t *testing.T) {
	for _, tc := range []struct {
		name, kind, status string
		addressed          bool
		fault              protocol.ErrorCode
	}{
		{name: "finished before Enter", kind: "task", status: "completed"},
		{name: "compaction before Enter", kind: "compaction", status: "running"},
		{name: "stopping and rejected", kind: "task", status: "stopping", fault: protocol.ErrorCodeConflict},
		{name: "agent during running task", kind: "task", status: "running", addressed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, id, provider := protocol.NodeID{1}, protocol.SessionID{2}, protocol.ProviderID{3}
			file := protocol.AttachmentID{4}
			model := protocol.DefaultConversationModel()
			model.ID = "fixture"
			session := protocol.DefaultSession()
			session.ID, session.Revision = id, 5
			session.Config.Provider, session.Config.Model = provider, model.ID
			session.Config.Mode, session.Config.Permission = protocol.WorkModeCode, protocol.PermissionAsk
			snapshot := protocol.DefaultSnapshot()
			snapshot.Node, snapshot.Sessions = node, []protocol.Session{session}
			snapshot.Providers = []protocol.ConversationProvider{{ID: provider, Enabled: true, Models: []protocol.ConversationModel{model}}}
			history := protocol.DefaultConversationSnapshot()
			history.Node, history.Sequence, history.Page.Session, history.Page.Revision = node, 1, id, 1
			history.Page.Runs = []protocol.ConversationRun{{
				Session: id, Turn: protocol.TurnID{5}, Sequence: 1, Revision: 1,
				Kind: protocol.ConversationRunKind(tc.kind), Status: protocol.ConversationStatus(tc.status),
			}}
			transport := &conversationTestTransport{snapshot: snapshot, conversation: history, failure: tc.fault}
			controller := client.New(transport)
			t.Cleanup(func() { _ = controller.Close() })
			if err := controller.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			changed := make(chan struct{}, 1)
			unwatch, err := controller.WatchConversation(t.Context(), id, func() {
				select {
				case changed <- struct{}{}:
				default:
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			defer unwatch()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			for {
				if state, ok := controller.Conversation(id); ok && state.Connected && state.Snapshot.Sequence == history.Sequence {
					break
				}
				select {
				case <-changed:
				case <-ctx.Done():
					t.Fatal("Client did not observe the conversation snapshot")
				}
			}
			cv := &viewmodel.Conversation{ID: id.String(), Node: node.String()}
			r := &Runtime{ctx: t.Context(), controller: controller, Preferences: &preferences.Store{},
				App:  shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}, Unassigned: []*viewmodel.Conversation{cv}}),
				busy: map[string]bool{}, uncertain: map[string]protocol.Request{},
				composerObserved: map[string]string{}, composerSaving: map[string]bool{}, composerRevisions: map[string]uint64{},
				composerWaiters: map[string][]func(bool){}, admittedSessions: map[string]protocol.Session{}}
			comp := r.App.Composer(cv.ID)
			// The composer still has its running frame when the user presses Enter.
			const text = "Use @notes for this check."
			ref := composer.Reference{Kind: composer.File, ID: "notes.txt", Label: "notes"}
			wantRef := protocol.ConversationReferenceTarget{Kind: "file", Data: ref.ID}
			if tc.addressed {
				wantRef = protocol.ConversationReferenceTarget{Kind: "agent", Data: protocol.RoleReference{ID: protocol.RoleID{6}, Revision: 1}}
				var ok bool
				ref, ok = composerReference(protocol.ConversationReference{Target: wantRef, Label: "notes"})
				if !ok {
					t.Fatal("fixture agent did not produce a composer reference")
				}
			}
			comp.Host, comp.Running, comp.Model, comp.Draft = cv.Node, true, modelKey(provider, model.ID), text
			comp.References = []composer.Reference{ref}
			comp.Attachments = []*composer.Attachment{{ID: file.String(), Name: "sample.txt", Status: composer.Ready}}
			comp.Focus()
			tester := ui.NewTester(func(c *ui.Context) {
				theme.Apply(c, "", theme.Light)
				kit.SetPreferences(c, kit.Preferences{})
				r.mu.Lock()
				callbacks := r.queue
				r.queue = nil
				r.mu.Unlock()
				for _, callback := range callbacks {
					callback(c)
				}
				view := &composer.Context{Models: []composer.Model{{ID: comp.Model, Name: model.ID}}}
				actions := &conversationActions{r: r, c: c, cv: cv, comp: comp}
				ui.Column(c).Fill().Justify(ui.End).Children(func() { composer.View(c, comp, view, actions) })
				kit.ToastHost(c)
			}, 760, 460)
			tester.SetLocale("en")
			tester.Frame()
			if !tester.Focused(i18n.In("en", "composer")) {
				t.Fatal("composer input is not focused")
			}
			tester.Key(0, ui.KeyEnter)
			for range 3 {
				tester.Frame()
				r.workers.Wait()
			}
			var commands []protocol.Request
			var kinds []string
			transport.mu.Lock()
			for _, request := range transport.requests {
				kinds = append(kinds, request.Command.Kind)
				switch request.Command.Kind {
				case "guide_turn", "queue_turn", "submit_turn":
					commands = append(commands, request)
				}
			}
			transport.mu.Unlock()
			if len(commands) != 1 || commands[0].Command.Kind != "submit_turn" {
				t.Fatalf("Enter sent %v, want one ready independent turn; draft=%q, UI=%v", kinds, comp.Draft, tester.Texts())
			}
			sent := commands[0].Command.Data.(protocol.CommandSubmitTurnPayload)
			if sent.Session != id || sent.ExpectedRevision != session.Revision || sent.Message.Text != text ||
				!slices.Equal(sent.Message.Attachments, []protocol.AttachmentID{file}) ||
				len(sent.Message.References) != 1 || sent.Message.References[0].Target != wantRef {
				t.Fatalf("fallback changed the captured input: %+v", sent)
			}
			if tc.fault != "" {
				if comp.Draft != text || len(comp.References) != 1 || len(comp.Attachments) != 1 || comp.Attachments[0].ID != file.String() {
					t.Fatal("rejected fallback lost the composer input")
				}
			} else if comp.Draft != "" || len(comp.References) != 0 || len(comp.Attachments) != 0 {
				t.Fatal("admitted fallback left the submitted input in the composer")
			}
		})
	}
}

func TestGenericTurnFailureTitle(t *testing.T) {
	for _, code := range []protocol.ErrorCode{protocol.ErrorCodeUnavailable, protocol.ErrorCodeInvalidRequest} {
		if got := failureKey(protocol.Fault{Code: code}); got != "turn_failed" {
			t.Errorf("failureKey(%v) = %q, want turn_failed", code, got)
		}
	}
}
