package client

import "github.com/ai-poet/cheaprouter-harness/internal/protocol"

// DiscussionApproval identifies a Bot approval wait in its own discussion.
type DiscussionApproval struct {
	Session protocol.SessionID
	Turn    protocol.TurnID
	Title   string
	Bot     string
}

func discussionApproval(session protocol.Session) (DiscussionApproval, bool) {
	run := session.Activity.Run
	if session.Delegation != nil || !session.Association.IsDirectoryDiscussion() || run == nil ||
		run.Origin != nil || run.Session != session.ID || run.Status != protocol.ConversationStatusRunning ||
		run.Speaker == nil || run.Speaker.Kind != protocol.ConversationSpeakerBot || run.Speaker.ID == "" || run.Speaker.Name == "" {
		return DiscussionApproval{}, false
	}
	return DiscussionApproval{Session: session.ID, Turn: run.Turn, Title: session.Activity.Title, Bot: run.Speaker.Name}, true
}

// PendingDiscussionApprovals returns the waits in this Node snapshot only.
func PendingDiscussionApprovals(snapshot protocol.Snapshot) []DiscussionApproval {
	var waits []DiscussionApproval
	for _, session := range snapshot.Sessions {
		if session.Activity.Waiting == nil || *session.Activity.Waiting != protocol.ActivityWaitingApproval {
			continue
		}
		if wait, ok := discussionApproval(session); ok {
			waits = append(waits, wait)
		}
	}
	return waits
}
