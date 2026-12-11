package live

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestApprovalAdviceRefreshesOnlyPendingLocalCard(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	snapshot := selectionSnapshot("Local conversation")
	id := snapshot.Sessions[0].ID
	run := protocol.DefaultConversationRun()
	run.Session, run.Turn, run.Status = id, protocol.NewTurnID(), protocol.ConversationStatusRunning
	run.Kind, run.Sequence, run.Revision = protocol.ConversationRunKindTask, 1, 1
	approval := protocol.DefaultConversationApproval()
	approval.ID, approval.Session, approval.Turn = protocol.NewApprovalID(), id, run.Turn
	approval.State, approval.Entry, approval.CanRemember = protocol.ConversationApprovalStatePending, "first-tool", true
	other := approval
	other.ID, other.Entry = protocol.NewApprovalID(), "second-tool"
	observed := protocol.DefaultConversationSnapshot()
	observed.Node, observed.Sequence, observed.Page.Session = snapshot.Node, 1, id
	observed.Page.Revision = 1
	observed.Page.Runs = []protocol.ConversationRun{run}
	observed.Page.Approvals = []protocol.ConversationApproval{approval, other}
	call := protocol.DefaultConversationPartToolCallPayload()
	call.Name = "Fixture tool"
	observed.Page.Entries = []protocol.ConversationEntry{
		{ID: approval.Entry, Turn: run.Turn, Sequence: 1, Author: "assistant", Parts: []protocol.ConversationPart{{Kind: "tool_call", Data: call}}},
		{ID: other.Entry, Turn: run.Turn, Sequence: 2, Author: "assistant", Parts: []protocol.ConversationPart{{Kind: "tool_call", Data: call}}},
	}
	transport := &conversationTestTransport{snapshot: snapshot, conversation: observed}
	controller := client.New(transport)
	if err := controller.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	updated := make(chan struct{}, 1)
	stop, err := controller.WatchConversation(ctx, id, func() {
		select {
		case updated <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for {
		if state, ok := controller.Conversation(id); ok && state.Connected && state.Snapshot.Sequence == 1 {
			break
		}
		select {
		case <-updated:
		case <-ctx.Done():
			t.Fatal("pending approvals were not observed")
		}
	}

	r := &Runtime{ctx: ctx, controller: controller}
	defer func() {
		cancel()
		r.observers.Wait()
	}()
	var mu sync.Mutex
	signal := make(chan struct{})
	armed := make(chan struct{})
	decision := ""
	r.SetApprovalAdvice(func(session protocol.SessionID, turn protocol.TurnID, pending protocol.ApprovalID) (string, string) {
		if session != id || turn != run.Turn {
			t.Fatalf("advice lookup used wrong session or turn: %v %v", session, turn)
		}
		if pending == approval.ID {
			return decision, "fixture reason"
		}
		if pending != other.ID {
			t.Fatalf("advice lookup used non-pending ID: %v", pending)
		}
		return "", ""
	}, func() <-chan struct{} {
		mu.Lock()
		defer mu.Unlock()
		select {
		case <-armed:
		default:
			close(armed)
		}
		return signal
	})
	wait := func(events <-chan struct{}) {
		t.Helper()
		select {
		case <-events:
		case <-ctx.Done():
			t.Fatal("approval advice observer did not wake")
		}
	}
	wait(armed)
	redraw := make(chan struct{}, 1)
	r.SetInvalidate(func() {
		select {
		case redraw <- struct{}{}:
		default:
		}
	})
	wait(redraw) // SetInvalidate initially wakes the window.

	cv := &viewmodel.Conversation{ID: id.String(), Node: snapshot.Node.String()}
	original := []composer.Approval{
		{ID: approval.ID.String(), Remember: true, Notices: []string{"Original notice"}},
		{ID: other.ID.String(), Remember: true},
	}
	project := func(locale string, readonly bool) []composer.Approval {
		view := &composer.Context{Readonly: readonly, Interactions: composer.Interactions{Approvals: original}}
		r.projectInteractionStates(cv, view, locale)
		return view.Interactions.Approvals
	}
	assertNotice := func(cards []composer.Approval, want ...string) {
		t.Helper()
		if len(cards) != 2 || cards[0].ID != original[0].ID || cards[1].ID != original[1].ID ||
			cards[0].Disabled || !cards[0].Remember || cards[0].Receipt || cards[0].Busy ||
			!slices.Equal(cards[0].Notices, want) || len(cards[1].Notices) != 0 {
			t.Fatalf("approval display = %+v; want notices %q on the original pending card", cards, want)
		}
	}
	publish := func(value string) {
		decision = value
		mu.Lock()
		previous := signal
		signal = make(chan struct{})
		close(previous)
		mu.Unlock()
		wait(redraw)
	}
	assertNotice(project("en", false), "Original notice")
	publish("approve")
	assertNotice(project("en", false), "Original notice", "AI suggests approving: fixture reason")
	assertNotice(project("en", true), "Original notice")
	assertNotice(r.interactionFlow(cv.ID).listed, "Original notice")
	publish("deny")
	assertNotice(project("zh-CN", false), "Original notice", "AI 建议拒绝：fixture reason")
	assertNotice(project("fr", false), "Original notice", "AI suggests denying: fixture reason")
	publish("")
	assertNotice(project("en", false), "Original notice")
	remote := &Runtime{parent: r, controller: controller}
	view := &composer.Context{Interactions: composer.Interactions{Approvals: original}}
	publish("approve")
	remote.projectInteractionStates(cv, view, "en")
	assertNotice(view.Interactions.Approvals, "Original notice")
	transport.mu.Lock()
	defer transport.mu.Unlock()
	for _, req := range transport.requests {
		if req.Command.Kind == "resolve_approval" {
			t.Fatal("advice display resolved an approval")
		}
	}
}

func TestApprovalAdviceDoesNotLookUpAnotherSessionOrClosedRequest(t *testing.T) {
	session := protocol.NewSessionID()
	page := protocol.ConversationPage{Session: session}
	approval := protocol.ConversationApproval{Session: session, State: protocol.ConversationApprovalStatePending}
	r := &Runtime{approvalAdvice: func(protocol.SessionID, protocol.TurnID, protocol.ApprovalID) (string, string) {
		t.Fatal("out-of-scope approval reached advice lookup")
		return "", ""
	}}
	if notice := r.approvalAdviceNotice(protocol.NewSessionID().String(), page, approval, "en"); notice != "" {
		t.Fatalf("cross-session approval displayed advice: %q", notice)
	}
	wrongPage := protocol.ConversationPage{Session: protocol.NewSessionID()}
	if notice := r.approvalAdviceNotice(session.String(), wrongPage, approval, "en"); notice != "" {
		t.Fatalf("cross-session page displayed advice: %q", notice)
	}
	approval.State = "cancelled"
	if notice := r.approvalAdviceNotice(session.String(), page, approval, "en"); notice != "" {
		t.Fatalf("closed approval displayed advice: %q", notice)
	}
}
