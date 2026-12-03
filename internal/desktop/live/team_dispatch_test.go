package live

import (
	"encoding/json"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestTeamDispatchReferenceRoundTrip(t *testing.T) {
	team := protocol.TeamProfile{ID: protocol.NewTeamID(), Key: "delivery", Name: "Delivery", Revision: 7, Members: []protocol.RoleID{protocol.NewRoleID()}}
	picker := squadReferences([]protocol.TeamProfile{{Name: "Empty"}, team})
	if len(picker) != 1 || len(picker[0].Children) != 1 || picker[0].Children[0].Alias != team.Key {
		t.Fatalf("team picker = %+v", picker)
	}
	input := conversationInput(composer.Message{Text: "@Delivery check the note", References: picker[0].Children})
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	if len(input.References) != 1 || input.References[0].Target.Kind != "team" {
		t.Fatalf("wire input = %s", raw)
	}
	got, ok := detail[protocol.TeamReference](input.References[0].Target.Data)
	if !ok || got != (protocol.TeamReference{ID: team.ID, Revision: team.Revision}) {
		t.Fatalf("recipient = %+v", got)
	}
	ref, ok := composerReference(input.References[0])
	if !ok || ref.Kind != composer.TeamRecipient || ref.Insert != picker[0].Children[0].Insert {
		t.Fatalf("restored draft reference = %+v", ref)
	}
	page := protocol.ConversationPage{Runs: []protocol.ConversationRun{{Turn: protocol.NewTurnID(), Kind: protocol.ConversationRunKindTask, Status: protocol.ConversationStatusRunning}}}
	if recipient, queue := composerGuidance(page, input); recipient != (protocol.TurnID{}) || !queue {
		t.Fatalf("addressed send used guidance: %v / %v", recipient, queue)
	}
}
