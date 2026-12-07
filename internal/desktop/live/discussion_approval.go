package live

import (
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type discussionApprovalCard struct {
	approval protocol.ConversationApproval
	page     protocol.ConversationPage
	source   client.DiscussionApproval
}

func discussionApprovalSource(language, title, bot string) string {
	if strings.TrimSpace(title) == "" {
		title = i18n.In(language, "conversation")
	}
	return i18n.In(language, "approval_discussion_source", "session", title, "bot", bot)
}

// The summary selects the specific waiting run; the conversation stream
// supplies the canonical tool card and its approval ID. Never substitute a
// newer run or a different discussion when a card is clicked.
func (r *Runtime) discussionApprovalCards(cv *viewmodel.Conversation, watch bool) []discussionApprovalCard {
	if r.parent != nil || r.controller == nil || !r.controller.Connected() ||
		(cv.Node != "" && cv.Node != r.controller.Target().String()) {
		return nil
	}
	from, ok := r.session(cv.ID)
	if !ok || from.Delegation != nil {
		return nil
	}
	var cards []discussionApprovalCard
	for _, wait := range client.PendingDiscussionApprovals(r.snapshot()) {
		if wait.Session == from.ID {
			continue
		}
		if watch {
			r.watchChild(wait.Session)
		}
		state, ready := r.conversationState(wait.Session)
		page := state.Snapshot.Page
		if !ready || !state.Connected || state.Removed || state.Err != nil || page.Session != wait.Session {
			continue
		}
		for _, approval := range page.Approvals {
			if approval.Session == wait.Session && approval.Turn == wait.Turn && approval.State == protocol.ConversationApprovalStatePending &&
				callAt(page, approval.Entry, approval.Index) != nil {
				cards = append(cards, discussionApprovalCard{approval, page, wait})
			}
		}
	}
	return cards
}
