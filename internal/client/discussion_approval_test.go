package client

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestDiscussionApprovalWaitsUseExactRun(t *testing.T) {
	group := activitySession(1, protocol.ConversationStatusRunning)
	group.Association = &protocol.ConversationAssociation{Directory: protocol.DirectoryTeam}
	group.Activity.Title = "Source discussion"
	group.Activity.Run.Session = group.ID
	group.Activity.Run.Speaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerBot, ID: "bot", Name: "Named Bot"}
	var feed activityFeed
	feed.observe(protocol.Snapshot{Sessions: []protocol.Session{group}})
	group.Activity.Waiting = new(protocol.ActivityWaitingApproval)
	snapshot := protocol.Snapshot{Sessions: []protocol.Session{group}}
	feed.observe(snapshot)
	if len(feed.notices) != 1 {
		t.Fatalf("got %d notices, want one exact discussion wait", len(feed.notices))
	}
	want := DiscussionApproval{Session: group.ID, Turn: group.Activity.Run.Turn, Title: "Source discussion", Bot: "Named Bot"}
	if notice := feed.notices[0]; notice.Kind != "approval" || notice.Discussion == nil || *notice.Discussion != want {
		t.Fatalf("notice = %+v, source = %+v", notice, notice.Discussion)
	}
	feed.observe(snapshot)
	if len(feed.notices) != 1 {
		t.Fatal("same wait produced a new notice")
	}
}
