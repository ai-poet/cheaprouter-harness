package live

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preferences"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestSilentTurnDoesNotConsumeComposerInputAsGuidance(t *testing.T) {
	page := protocol.DefaultConversationPage()
	run := protocol.DefaultConversationRun()
	run.Turn = protocol.TurnID{1}
	run.Kind = protocol.ConversationRunKindTask
	run.Status = protocol.ConversationStatusRunning
	input := protocol.ConversationInput{Text: "A new user message"}
	page.Runs = []protocol.ConversationRun{run}
	if turn, queue := composerGuidance(page, input); turn != run.Turn || queue {
		t.Fatal("ordinary running turn did not accept guidance")
	}
	page.Runs[0].Silent = true
	if turn, queue := composerGuidance(page, input); turn != (protocol.TurnID{}) || !queue {
		t.Fatal("user input was sent as guidance to a silent turn")
	}
}

func TestGroupOwnerPreReviewIsNotAnOrdinaryChat(t *testing.T) {
	id := protocol.SessionID{1}
	session := protocol.DefaultSession()
	session.ID = id
	session.Association = &protocol.ConversationAssociation{Namespace: protocol.DirectoryNamespace, Kind: "owner_pre_review", ID: "review-1"}
	got := Sidebar(protocol.Snapshot{Sessions: []protocol.Session{session}}, preferences.Data{})
	if len(got.Unassigned) != 1 || !got.Unassigned[0].OwnerReview || got.Unassigned[0].Directory != nil {
		t.Fatalf("owner pre-review became a normal directory contact or lost explicit access: %+v", got.Unassigned)
	}
	session.Association.Namespace = "plugin:sample"
	if session.Association.IsOwnerReview() {
		t.Fatal("plugin association classified as native owner review")
	}
}
