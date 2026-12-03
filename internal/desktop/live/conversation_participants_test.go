package live

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type participantActions struct {
	referenceViewActions
	edited string
}

func (a *participantActions) Edit(turn string) { a.edited = turn }

func TestGroupConversationParticipantRows(t *testing.T) {
	const locale = "en"
	lead, guidance, peer, pending := protocol.TurnID{1}, protocol.TurnID{2}, protocol.TurnID{3}, protocol.TurnID{4}
	user := &protocol.ConversationSpeaker{Kind: "user", ID: "owner"}
	system := &protocol.ConversationSpeaker{Kind: "system", ID: "module:calendar", Name: "Calendar"}
	planner := &protocol.ConversationSpeaker{Kind: "bot", ID: "planner", Name: "Planner", Portrait: "ow-bear-red-panda"}
	reviewer := &protocol.ConversationSpeaker{Kind: "bot", ID: "reviewer", Name: "Reviewer", Portrait: "ow-fox-orange"}
	dispatcher := &protocol.ConversationSpeaker{Kind: "bot", ID: "triage", Name: "Triage"}
	text := func(value string) []protocol.ConversationPart {
		return []protocol.ConversationPart{{Kind: "text", Data: value}}
	}
	page := protocol.DefaultConversationPage()
	page.Runs = []protocol.ConversationRun{
		{Turn: lead, Sequence: 1, Status: "completed", InputSpeaker: user, Speaker: planner},
		{Turn: guidance, Sequence: 2, Status: "completed", Joined: &lead, InputSpeaker: system, Speaker: planner},
		{Turn: peer, Sequence: 3, Status: "running", Joined: &lead, InputSpeaker: dispatcher, Speaker: reviewer},
	}
	page.Entries = []protocol.ConversationEntry{
		{Turn: lead, Sequence: 1, Author: "user", Parts: text("[System] Check the agenda.")},
		{Turn: lead, Sequence: 2, Author: "assistant", Parts: text("First proposal.")},
		{Turn: guidance, Sequence: 3, Author: "user", Parts: text("Meeting moved.")},
		{Turn: lead, Sequence: 4, Author: "assistant", Parts: text("Updated proposal.")},
		{Turn: peer, Sequence: 5, Author: "user", Parts: text("Please review.")},
	}
	page.Queue.Items = []protocol.ConversationPending{
		{Turn: pending, Preview: "Another calendar update", InputSpeaker: system},
	}
	state := client.ConversationState{Connected: true, Snapshot: protocol.ConversationSnapshot{Page: page, Drafts: []protocol.ConversationDraft{
		{ID: "review", Turn: peer, Author: "assistant", Parts: text("Review in progress.")},
	}}}
	turns, session, _, queue := Conversation(state, locale)
	if len(turns) != 2 || len(turns[0].Segments) != 2 || len(turns[0].Segments[1].Inputs) != 1 || turns[0].Reply.Speaker.ID != planner.ID ||
		turns[0].Segments[1].Inputs[0].Speaker.ID != system.ID ||
		turns[1].ID != peer.String() || turns[1].InputSpeaker.ID != dispatcher.ID || turns[1].User != "Please review." ||
		turns[1].Reply.Speaker.Portrait != reviewer.Portrait ||
		len(turns[1].Reply.Blocks) != 1 || turns[1].Reply.Blocks[0].Text != "Review in progress." {
		t.Fatalf("completion grouping lost a participant or merged separate replies: %+v", turns)
	}
	if len(queue) != 1 || !queue[0].NoEdit || queue[0].Notice || queue[0].Text != "Another calendar update" {
		t.Fatalf("queued system input lost its preview or became editable: %+v", queue)
	}
	view, actions := conversation.New(), &participantActions{}
	tester := ui.NewTesterWith(func(c *ui.Context) {
		kit.SetPreferences(c, kit.Preferences{})
		ui.Column(c).Fill().Children(func() { conversation.View(c, view, "participants", turns, &session, actions) })
	}, 960, 1100, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true, ReduceTransparency: true}})
	tester.SetLocale(locale)
	tester.Frame()
	tester.Frame()
	var bottom float32
	for _, label := range []string{
		i18n.In(locale, "conversation_participant_user"), "[System] Check the agenda.", "Planner", "First proposal.",
		"Calendar", "Meeting moved.", "Updated proposal.", "Triage", "Please review.", "Reviewer", "Review in progress.",
	} {
		row, ok := tester.Find(label)
		if !ok || row.Y < bottom {
			t.Fatalf("missing or out-of-order %q: %q", label, tester.Texts())
		}
		bottom = row.Y + row.H
	}
	localInput, _ := tester.Find("[System] Check the agenda.")
	systemInput, _ := tester.Find("Meeting moved.")
	if systemInput.X >= localInput.X || !tester.HasText(i18n.In(locale, "conversation_participant_system")) {
		t.Fatalf("named system input did not use the non-user layout: %q", tester.Texts())
	}
	edit, count := i18n.In(locale, "message_edit"), 0
	for _, label := range tester.Texts() {
		if label == edit {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("only local input should have Edit, got %d: %q", count, tester.Texts())
	}
	if err := tester.Click(edit); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if actions.edited != lead.String() {
		t.Fatalf("local Edit acted on %q, want %q", actions.edited, lead.String())
	}
}
